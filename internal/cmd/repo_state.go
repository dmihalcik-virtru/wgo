package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/discovery"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/store"
)

// resolveMainRepo returns the cleaned filesystem root of the main jj workspace
// containing path, falling back to the workspace root if MainWorkspaceRoot
// fails.
func resolveMainRepo(jjc jj.Client, path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("failed to resolve path: %w", err)
	}
	if mainRoot, err := jjc.MainWorkspaceRoot(absPath); err == nil && mainRoot != "" {
		return filepath.Clean(mainRoot), nil
	}
	root, err := jjc.Root(absPath)
	if err != nil {
		return "", fmt.Errorf("failed to get repository root: %w", err)
	}
	return filepath.Clean(root), nil
}

// originRemoteURL returns the "origin" remote URL for repoPath, or "" if
// unavailable.
func originRemoteURL(jjc jj.Client, repoPath string) string {
	remotes, err := jjc.RemoteURLs(repoPath)
	if err != nil {
		return ""
	}
	return remotes["origin"]
}

// canonicalPath cleans p, makes it absolute, and resolves symlinks on the
// deepest existing ancestor. Unlike filepath.EvalSymlinks, it still normalizes
// macOS /var -> /private/var when the leaf directory has already been deleted.
func canonicalPath(p string) string {
	if p == "" {
		return ""
	}
	clean := filepath.Clean(p)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	cur := clean
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
	}
}

// discoverySearchRoots returns the deduplicated list of directories to scan
// for repositories: [discovery] base_dirs plus [worktree] mains_dir when
// mains_dir is configured outside base_dirs.
func discoverySearchRoots(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	var roots []string
	seen := map[string]bool{}
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		canon := canonicalPath(clean)
		if seen[canon] {
			return
		}
		seen[canon] = true
		roots = append(roots, clean)
	}
	for _, dir := range cfg.Discovery.BaseDirs {
		add(dir)
	}
	if mains := strings.TrimSpace(cfg.Worktree.MainsDir); mains != "" {
		if mostSpecificRoot(mains, roots) == "" {
			add(mains)
		}
	}
	return roots
}

// discoverMainRepos walks [discovery] base_dirs (and [worktree] mains_dir if
// configured outside base_dirs), excluding [rig] dir, resolves each discovered
// repository or secondary workspace to its MainWorkspaceRoot, and returns the
// sorted, deduplicated list of live jj main clone paths.
func discoverMainRepos(cfg *config.Config, jjc jj.Client) []string {
	roots := discoverySearchRoots(cfg)
	if len(roots) == 0 {
		return nil
	}
	d := discovery.New(
		roots,
		cfg.Discovery.ScanDepth,
		cfg.Discovery.ExcludePatterns,
		discovery.ExcludeRoots(cfg.Rig.Dir),
	)
	discovered, err := d.DiscoverAll()
	if err != nil {
		return nil
	}
	sort.Slice(discovered, func(i, j int) bool { return discovered[i].Path < discovered[j].Path })

	seen := map[string]bool{}
	var out []string
	for _, r := range discovered {
		main := r.MainRepo()
		if main == "" || !jjc.IsRepo(main) {
			continue
		}
		main = filepath.Clean(main)
		canon := canonicalPath(main)
		if seen[canon] {
			continue
		}
		seen[canon] = true
		out = append(out, main)
	}
	sort.Strings(out)
	return out
}

// StateRepoActionKind classifies a single entry in state.Repos during
// read-only inspection or safe state reconciliation.
type StateRepoActionKind int

const (
	// StateActionKeep is a live main clone already keyed by MainWorkspaceRoot.
	StateActionKeep StateRepoActionKind = iota
	// StateActionMigrate is a live secondary workspace (or duplicate alias)
	// that should be migrated to MainRoot.
	StateActionMigrate
	// StateActionPrune is a missing directory whose configured root (or parent
	// directory) is mounted and accessible, so it is safe to prune from state.
	StateActionPrune
	// StateActionUnmounted is a missing directory under a missing/unmounted
	// root, guarded so it is never mistaken for a deleted directory.
	StateActionUnmounted
	// StateActionNotRepo is an existing path on disk that has no .jj directory.
	StateActionNotRepo
	// StateActionUnreadable is a path whose status could not be checked due to
	// a non-NotExist OS error (e.g. permission denied).
	StateActionUnreadable
)

// StateRepoEntry is the read-only reconciliation verdict for one state.Repos key.
type StateRepoEntry struct {
	Path      string
	Kind      StateRepoActionKind
	MainRoot  string
	RemoteURL string
	Root      string
	Detail    string
}

// StateRepoPlan is the sorted set of reconciliation actions for state.Repos.
type StateRepoPlan struct {
	Entries []StateRepoEntry
}

// HasFixes reports whether the plan contains any safe prune or migrate actions.
func (p StateRepoPlan) HasFixes() bool {
	for _, e := range p.Entries {
		if e.Kind == StateActionPrune || e.Kind == StateActionMigrate {
			return true
		}
	}
	return false
}

// Apply applies all safe prune and migrate actions in p to state. It only
// touches entries still present in state.Repos and never modifies any
// repository on disk.
func (p StateRepoPlan) Apply(state *store.State) (pruned, migrated []StateRepoEntry) {
	if state == nil {
		return nil, nil
	}
	for _, e := range p.Entries {
		if _, exists := state.Repos[e.Path]; !exists {
			continue
		}
		switch e.Kind {
		case StateActionPrune:
			state.UntrackRepo(e.Path)
			pruned = append(pruned, e)
		case StateActionMigrate:
			if state.MigrateRepo(e.Path, e.MainRoot, e.RemoteURL) {
				migrated = append(migrated, e)
			}
		}
	}
	return pruned, migrated
}

// planStateRepos inspects every key in state.Repos read-only and classifies it
// for reporting or safe state-only reconciliation.
func planStateRepos(cfg *config.Config, jjc jj.Client, state *store.State) StateRepoPlan {
	if state == nil || len(state.Repos) == 0 {
		return StateRepoPlan{}
	}
	jjc = readOnlyJJ(jjc)
	keys := make([]string, 0, len(state.Repos))
	for p := range state.Repos {
		keys = append(keys, p)
	}
	sort.Strings(keys)

	plan := StateRepoPlan{Entries: make([]StateRepoEntry, 0, len(keys))}
	for _, p := range keys {
		info, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			if safe, root := checkPruneGuard(cfg, p); safe {
				plan.Entries = append(plan.Entries, StateRepoEntry{
					Path: p,
					Kind: StateActionPrune,
				})
			} else {
				plan.Entries = append(plan.Entries, StateRepoEntry{
					Path: p,
					Kind: StateActionUnmounted,
					Root: root,
				})
			}
			continue
		}
		if err != nil {
			plan.Entries = append(plan.Entries, StateRepoEntry{
				Path:   p,
				Kind:   StateActionUnreadable,
				Detail: err.Error(),
			})
			continue
		}
		if !info.IsDir() || !jjc.IsRepo(p) {
			plan.Entries = append(plan.Entries, StateRepoEntry{
				Path: p,
				Kind: StateActionNotRepo,
			})
			continue
		}

		mainRoot, err := jjc.MainWorkspaceRoot(p)
		if err != nil || mainRoot == "" {
			plan.Entries = append(plan.Entries, StateRepoEntry{
				Path:     p,
				Kind:     StateActionKeep,
				MainRoot: filepath.Clean(p),
			})
			continue
		}
		mainRoot = filepath.Clean(mainRoot)

		needsMigrate := canonicalPath(p) != canonicalPath(mainRoot)
		if !needsMigrate && p != mainRoot {
			if _, dup := state.Repos[mainRoot]; dup {
				needsMigrate = true
			}
		}
		if needsMigrate {
			remoteURL := ""
			if state.Repos[mainRoot].RemoteURL == "" && state.Repos[p].RemoteURL == "" {
				remoteURL = originRemoteURL(jjc, mainRoot)
			}
			plan.Entries = append(plan.Entries, StateRepoEntry{
				Path:      p,
				Kind:      StateActionMigrate,
				MainRoot:  mainRoot,
				RemoteURL: remoteURL,
			})
			continue
		}

		plan.Entries = append(plan.Entries, StateRepoEntry{
			Path:     p,
			Kind:     StateActionKeep,
			MainRoot: mainRoot,
		})
	}
	return plan
}

// collectDoctorRepos returns the sorted, deduplicated list of main clone paths
// to inspect (combining discovery with live state.Repos entries) alongside the
// read-only StateRepoPlan for state.Repos.
func collectDoctorRepos(cfg *config.Config, jjc jj.Client, state *store.State) ([]string, StateRepoPlan) {
	plan := planStateRepos(cfg, jjc, state)

	seen := map[string]bool{}
	var repos []string
	add := func(mainRoot string) {
		if mainRoot == "" {
			return
		}
		mainRoot = filepath.Clean(mainRoot)
		canon := canonicalPath(mainRoot)
		if seen[canon] {
			return
		}
		seen[canon] = true
		repos = append(repos, mainRoot)
	}

	for _, main := range discoverMainRepos(cfg, jjc) {
		add(main)
	}

	for _, e := range plan.Entries {
		if e.Kind == StateActionKeep || e.Kind == StateActionMigrate {
			add(e.MainRoot)
		}
	}

	sort.Strings(repos)
	return repos, plan
}

// checkPruneGuard verifies that a missing state.Repos path is genuinely deleted
// rather than hidden behind an unmounted discovery, mains, or worktrees root.
//
// If path falls beneath any configured root (discovery.base_dirs,
// worktree.mains_dir, worktree.worktrees_dir), the most-specific matching root
// must exist as an accessible directory. Otherwise, path's immediate parent
// directory must exist as an accessible directory.
func checkPruneGuard(cfg *config.Config, path string) (safe bool, guardedRoot string) {
	if root := mostSpecificRoot(path, configuredRoots(cfg)); root != "" {
		if isAccessibleDir(root) {
			return true, ""
		}
		return false, root
	}
	clean := filepath.Clean(path)
	parent := filepath.Dir(clean)
	if parent != "" && parent != clean && isAccessibleDir(parent) {
		return true, ""
	}
	return false, parent
}

func configuredRoots(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	var raw []string
	raw = append(raw, cfg.Discovery.BaseDirs...)
	if cfg.Worktree.MainsDir != "" {
		raw = append(raw, cfg.Worktree.MainsDir)
	}
	if cfg.Worktree.WorktreesDir != "" {
		raw = append(raw, cfg.Worktree.WorktreesDir)
	}
	seen := map[string]bool{}
	var roots []string
	for _, r := range raw {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		r = filepath.Clean(r)
		if seen[r] {
			continue
		}
		seen[r] = true
		roots = append(roots, r)
	}
	return roots
}

func mostSpecificRoot(path string, roots []string) string {
	cleanPath := filepath.Clean(path)
	canonPath := canonicalPath(path)

	best := ""
	bestLen := -1
	for _, root := range roots {
		cleanRoot := filepath.Clean(root)
		canonRoot := canonicalPath(root)
		matched := isUnderDir(cleanPath, cleanRoot) ||
			(canonPath != "" && canonRoot != "" && isUnderDir(canonPath, canonRoot))
		if matched && len(cleanRoot) > bestLen {
			best = root
			bestLen = len(cleanRoot)
		}
	}
	return best
}

func isUnderDir(path, root string) bool {
	if path == "" || root == "" {
		return false
	}
	if path == root {
		return true
	}
	sep := string(filepath.Separator)
	if root == sep {
		return strings.HasPrefix(path, sep)
	}
	return strings.HasPrefix(path, root+sep)
}

func isAccessibleDir(dir string) bool {
	if dir == "" {
		return false
	}
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}
