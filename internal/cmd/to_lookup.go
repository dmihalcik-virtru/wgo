package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/discovery"
	gh "github.com/dmihalcik-virtru/wgo/internal/github"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/rigref"
)

// remoteCheckWorkers bounds concurrent `jj git remote list` probes across
// distinct discovered main clones.
const remoteCheckWorkers = 8

// readOnlyJJ returns a non-snapshotting copy when jjc is a *jj.CLIClient, so
// lookup probes never snapshot unrelated working trees.
func readOnlyJJ(jjc jj.Client) jj.Client {
	if cli, ok := jjc.(*jj.CLIClient); ok {
		return cli.ReadOnly()
	}
	return jjc
}

func rigUnderCfg(cfg *config.Config, path string) bool {
	if cfg == nil || strings.TrimSpace(cfg.Rig.Dir) == "" || strings.TrimSpace(path) == "" {
		return false
	}
	if rigref.UnderDir(cfg.Rig.Dir, path) {
		return true
	}
	return rigref.UnderDir(absResolved(cfg.Rig.Dir), absResolved(path))
}

// worktreeDestPath builds the workspace directory path createWorktree uses for
// parsed and branch.
func worktreeDestPath(worktreesDir string, parsed *gh.ParsedURL, branch string) string {
	if parsed.Type == gh.URLTypePR {
		return filepath.Join(worktreesDir,
			"pr-"+parsed.Identifier+"-"+gh.SanitizeBranch(branch),
			parsed.Owner, parsed.Repo)
	}
	return filepath.Join(worktreesDir, gh.SanitizeBranch(branch), parsed.Repo)
}

// canonicalWorktreePath returns the path createWorktree would create for parsed
// and branch, or "" when worktrees_dir is unset.
func canonicalWorktreePath(cfg *config.Config, parsed *gh.ParsedURL, branch string) string {
	if cfg == nil || cfg.Worktree.WorktreesDir == "" || branch == "" {
		return ""
	}
	return worktreeDestPath(cfg.Worktree.WorktreesDir, parsed, branch)
}

// mainRepoForCheckout resolves a jj checkout's main workspace root directly
// from its .jj/repo entry (a directory in main clones; a pointer file in
// secondary workspaces) without spawning jj.
func mainRepoForCheckout(checkoutPath string) string {
	jjDir := filepath.Join(checkoutPath, ".jj")
	repoEntry := filepath.Join(jjDir, "repo")
	info, err := os.Stat(repoEntry)
	if err != nil || info.IsDir() {
		return checkoutPath
	}
	data, err := os.ReadFile(repoEntry)
	if err != nil {
		return checkoutPath
	}
	target := strings.TrimSpace(string(data))
	if target == "" {
		return checkoutPath
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(jjDir, target)
	}
	target = filepath.Clean(target)
	suffix := string(filepath.Separator) + filepath.Join(".jj", "repo")
	if strings.HasSuffix(target, suffix) {
		return strings.TrimSuffix(target, suffix)
	}
	return checkoutPath
}

// workspaceCarriesAny reports whether workspacePath is a jj checkout whose
// nearest bookmarked ancestor(s) carry any non-empty bookmark in bookmarks.
// Checking all bookmarks on heads(::@ & bookmarks()) rather than only the
// alphabetically first avoids missing a target that shares a commit with a
// pr-<N>-* pin or another bookmark.
func workspaceCarriesAny(jjc jj.Client, workspacePath string, bookmarks []string) bool {
	if !discovery.IsRepo(workspacePath) {
		return false
	}
	entries, err := jjc.Log(workspacePath, "heads(::@ & bookmarks())")
	if err != nil {
		return false
	}
	for _, e := range entries {
		for _, b := range e.Bookmarks {
			if b != "" && slices.Contains(bookmarks, b) {
				return true
			}
		}
	}
	return false
}

// checkCanonicalCheckout stats the canonical destination path before any
// discovery walk. PR workspaces sit at <worktrees_dir>/pr-<N>-<slug>/<owner>/<repo>,
// one level deeper than the default discovery.scan_depth, so checking the
// destination directly turns repeat `wgo to` runs into a single stat + read.
//
// When wtPath belongs to owner/repo, its main repo path is returned even if @
// moved off bookmarks so callers need not rediscover the clone.
func checkCanonicalCheckout(jjc jj.Client, cfg *config.Config, wtPath, owner, repo string, bookmarks []string) (string, string) {
	if wtPath == "" || rigUnderCfg(cfg, wtPath) || !discovery.IsRepo(wtPath) {
		return "", ""
	}
	mainRepo := mainRepoForCheckout(wtPath)
	if rigUnderCfg(cfg, mainRepo) || !discovery.IsRepo(mainRepo) {
		return "", ""
	}
	ro := readOnlyJJ(jjc)
	if !matchesRemote(ro, mainRepo, owner, repo) {
		return "", ""
	}
	if workspaceCarriesAny(ro, wtPath, bookmarks) {
		return wtPath, mainRepo
	}
	return "", mainRepo
}

// workingCopiesForBookmarkRevset selects working-copy commits in a repo whose
// nearest local bookmark (`heads(::W & bookmarks())`) includes bm: descendants
// of bm that do not pass through any proper descendant of bm carrying a local
// bookmark.
func workingCopiesForBookmarkRevset(bm string) string {
	b := fmt.Sprintf("bookmarks(exact:%q)", bm)
	return fmt.Sprintf("(working_copies() & (%s:: ~ (((%s:: ~ %s) & bookmarks())::)))", b, b, b)
}

// findWorkspaceOnBookmark finds a live, non-rig workspace attached to mainRepo
// whose @ sits on any of bookmarks, in one `jj log` + `jj workspace list` pair
// rather than one `jj log` per workspace.
func findWorkspaceOnBookmark(jjc jj.Client, cfg *config.Config, mainRepo string, bookmarks []string, preferredPath string) string {
	var validBMs []string
	var clauses []string
	for _, bm := range bookmarks {
		if bm == "" {
			continue
		}
		validBMs = append(validBMs, bm)
		clauses = append(clauses, workingCopiesForBookmarkRevset(bm))
	}
	if len(validBMs) == 0 {
		return ""
	}

	entries, err := jjc.Log(mainRepo, strings.Join(clauses, " | "))
	if err != nil || len(entries) == 0 {
		return ""
	}

	workspaces, err := jjc.ListWorkspaces(mainRepo)
	if err != nil || len(workspaces) == 0 {
		return ""
	}

	live := make([]jj.Workspace, 0, len(workspaces))
	for _, ws := range workspaces {
		if rigUnderCfg(cfg, ws.Path) {
			continue
		}
		if _, orphaned, err := jj.OrphanReason(ws); err != nil || orphaned {
			continue
		}
		live = append(live, ws)
	}
	if len(live) == 0 {
		return ""
	}

	commitSet := make(map[string]bool, len(entries))
	for _, e := range entries {
		commitSet[e.CommitID] = true
	}
	hitCount := 0
	for _, ws := range live {
		if commitSet[ws.CommitID] {
			hitCount++
		}
	}
	if hitCount == 0 {
		return ""
	}

	// Single bookmark or single live match: no ambiguity across bookmarks.
	if len(validBMs) == 1 || hitCount == 1 {
		return pickBestWorkspace(live, commitSet, validBMs, preferredPath, mainRepo)
	}

	// Multiple bookmarks and multiple live matches (e.g. a pinned PR workspace
	// alongside a divergent local branch workspace of the same name): resolve
	// in validBMs preference order.
	for _, bm := range validBMs {
		bmEntries, err := jjc.Log(mainRepo, workingCopiesForBookmarkRevset(bm))
		if err != nil || len(bmEntries) == 0 {
			continue
		}
		bmCommits := make(map[string]bool, len(bmEntries))
		for _, e := range bmEntries {
			bmCommits[e.CommitID] = true
		}
		if chosen := pickBestWorkspace(live, bmCommits, []string{bm}, preferredPath, mainRepo); chosen != "" {
			return chosen
		}
	}
	return ""
}

// pickBestWorkspace chooses among live workspaces whose CommitID is in commits,
// preferring the canonical destination path, then a workspace named after one
// of bms, then any secondary workspace over the main clone's "default".
func pickBestWorkspace(live []jj.Workspace, commits map[string]bool, bms []string, preferredPath, mainRepo string) string {
	var cands []jj.Workspace
	for _, ws := range live {
		if commits[ws.CommitID] {
			cands = append(cands, ws)
		}
	}
	if len(cands) == 0 {
		return ""
	}
	if len(cands) == 1 {
		return cands[0].Path
	}

	if want := absResolved(preferredPath); want != "" {
		for _, ws := range cands {
			if absResolved(ws.Path) == want {
				return ws.Path
			}
		}
	}
	for _, bm := range bms {
		sanitized := gh.SanitizeBranch(bm)
		for _, ws := range cands {
			if ws.Name == bm || ws.Name == sanitized {
				return ws.Path
			}
		}
	}
	mainAbs := absResolved(mainRepo)
	for _, ws := range cands {
		if ws.Name != "default" && absResolved(ws.Path) != mainAbs {
			return ws.Path
		}
	}
	return cands[0].Path
}

// discoveredMainRepos collapses all discovered checkouts into their unique main
// repository roots, skipping paths already in seen. Many workspaces of one repo
// collapse to a single entry before any jj subprocess runs.
func discoveredMainRepos(cfg *config.Config, seen map[string]bool) []string {
	if cfg == nil {
		return nil
	}
	repos, err := discovery.FromConfig(cfg).DiscoverAll()
	if err != nil {
		return nil
	}
	var out []string
	for _, r := range repos {
		main := r.Path
		if r.IsWorktree && r.MainRepoPath != "" {
			main = r.MainRepoPath
		}
		main = filepath.Clean(main)
		if rigUnderCfg(cfg, main) {
			continue
		}
		key := absResolved(main)
		if key == "" || seen[key] {
			continue
		}
		if !discovery.IsRepo(main) {
			continue
		}
		seen[key] = true
		out = append(out, main)
	}
	return out
}

// filterMatchingRemotes keeps the candidates whose remotes match owner/repo,
// probing concurrently with a read-only client while preserving candidate order.
func filterMatchingRemotes(jjc jj.Client, candidates []string, owner, repo string) []string {
	if len(candidates) == 0 {
		return nil
	}
	ro := readOnlyJJ(jjc)
	if len(candidates) == 1 {
		if matchesRemote(ro, candidates[0], owner, repo) {
			return candidates
		}
		return nil
	}

	matched := make([]bool, len(candidates))
	sem := make(chan struct{}, remoteCheckWorkers)
	var wg sync.WaitGroup
	for i, path := range candidates {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, path string) {
			defer wg.Done()
			defer func() { <-sem }()
			matched[i] = matchesRemote(ro, path, owner, repo)
		}(i, path)
	}
	wg.Wait()

	var out []string
	for i, path := range candidates {
		if matched[i] {
			out = append(out, path)
		}
	}
	return out
}

// firstMatchingMainRepo locates the main clone for owner/repo, checking the
// canonical <mains_dir>/<owner>/<repo> path before walking discovery.
func firstMatchingMainRepo(jjc jj.Client, cfg *config.Config, owner, repo string) string {
	seen := map[string]bool{}
	ro := readOnlyJJ(jjc)
	if cfg != nil && cfg.Worktree.MainsDir != "" {
		dest := filepath.Join(cfg.Worktree.MainsDir, owner, repo)
		if !rigUnderCfg(cfg, dest) && discovery.IsRepo(dest) {
			seen[absResolved(dest)] = true
			if matchesRemote(ro, dest, owner, repo) {
				return dest
			}
		}
	}
	matched := filterMatchingRemotes(jjc, discoveredMainRepos(cfg, seen), owner, repo)
	if len(matched) > 0 {
		return matched[0]
	}
	return ""
}

// lookupExistingCheckout searches for an existing checkout of bookmarks on
// owner/repo and also returns the matched main clones (if any) so a miss can
// reuse the clone without repeating discovery.
func lookupExistingCheckout(jjc jj.Client, cfg *config.Config, owner, repo string, bookmarks []string, canonicalPath string) (string, []string) {
	existing, verifiedMain := checkCanonicalCheckout(jjc, cfg, canonicalPath, owner, repo, bookmarks)
	if existing != "" {
		return existing, []string{verifiedMain}
	}

	seen := map[string]bool{}
	var clones []string
	ro := readOnlyJJ(jjc)

	if cfg != nil && cfg.Worktree.MainsDir != "" {
		dest := filepath.Join(cfg.Worktree.MainsDir, owner, repo)
		if !rigUnderCfg(cfg, dest) && discovery.IsRepo(dest) {
			destKey := absResolved(dest)
			seen[destKey] = true
			if destKey == absResolved(verifiedMain) || matchesRemote(ro, dest, owner, repo) {
				clones = append(clones, dest)
				if ws := findWorkspaceOnBookmark(jjc, cfg, dest, bookmarks, canonicalPath); ws != "" {
					return ws, clones
				}
			}
		}
	}

	if verifiedMain != "" {
		if key := absResolved(verifiedMain); key != "" && !seen[key] {
			seen[key] = true
			clones = append(clones, verifiedMain)
			if ws := findWorkspaceOnBookmark(jjc, cfg, verifiedMain, bookmarks, canonicalPath); ws != "" {
				return ws, clones
			}
		}
	}

	for _, clone := range filterMatchingRemotes(jjc, discoveredMainRepos(cfg, seen), owner, repo) {
		clones = append(clones, clone)
		if ws := findWorkspaceOnBookmark(jjc, cfg, clone, bookmarks, canonicalPath); ws != "" {
			return ws, clones
		}
	}

	return "", clones
}

// findExistingCheckoutForBranch looks up an existing workspace when runToBranch
// has already resolved repoPath.
func findExistingCheckoutForBranch(jjc jj.Client, cfg *config.Config, repoPath, owner, repo string, bookmarks []string, canonicalPath string) string {
	if existing, _ := checkCanonicalCheckout(jjc, cfg, canonicalPath, owner, repo, bookmarks); existing != "" {
		return existing
	}
	if ws := findWorkspaceOnBookmark(jjc, cfg, repoPath, bookmarks, canonicalPath); ws != "" {
		return ws
	}
	seen := map[string]bool{absResolved(repoPath): true}
	for _, clone := range filterMatchingRemotes(jjc, discoveredMainRepos(cfg, seen), owner, repo) {
		if ws := findWorkspaceOnBookmark(jjc, cfg, clone, bookmarks, canonicalPath); ws != "" {
			return ws
		}
	}
	return ""
}

// findExistingCheckout searches discovered repos for one whose remotes match
// owner/repo and has a workspace whose @ carries any of bookmarks.
func findExistingCheckout(jjc jj.Client, cfg *config.Config, owner, repo string, bookmarks []string) (string, error) {
	existing, _ := lookupExistingCheckout(jjc, cfg, owner, repo, bookmarks, "")
	if existing != "" {
		return existing, nil
	}
	return "", fmt.Errorf("not found")
}

// matchesRemote checks if any of a repo's remotes match the given owner/repo.
// This handles fork setups where origin is a fork and upstream is the canonical repo.
func matchesRemote(jjc jj.Client, repoPath, owner, repo string) bool {
	target := owner + "/" + repo
	remotes, err := jjc.RemoteURLs(repoPath)
	if err != nil {
		return false
	}
	for _, remoteURL := range remotes {
		// Handle HTTPS (github.com/owner/repo.git), SSH (git@github.com:owner/repo.git),
		// and local path remotes used in tests (/tmp/.../owner/repo.git).
		remoteURL = strings.TrimSuffix(remoteURL, ".git")
		if remoteURL == target || strings.HasSuffix(remoteURL, "/"+target) || strings.HasSuffix(remoteURL, ":"+target) {
			return true
		}
	}
	return false
}
