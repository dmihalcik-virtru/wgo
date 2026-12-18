package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/discovery"
	gh "github.com/dmihalcik-virtru/wgo/internal/github"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/jjtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingJJClient wraps a real *jj.CLIClient and counts read invocations so
// lookup tests can pin the subprocess budget directly rather than inferring it
// from wall-clock timings.
type countingJJClient struct {
	*jj.CLIClient
	remoteURLs      atomic.Int64
	logs            atomic.Int64
	listWorkspaces  atomic.Int64
	nearestBookmark atomic.Int64
}

func newCountingJJ() *countingJJClient {
	return &countingJJClient{CLIClient: jj.NewCLI()}
}

func (c *countingJJClient) reset() {
	c.remoteURLs.Store(0)
	c.logs.Store(0)
	c.listWorkspaces.Store(0)
	c.nearestBookmark.Store(0)
}

func (c *countingJJClient) RemoteURLs(path string) (map[string]string, error) {
	c.remoteURLs.Add(1)
	return c.CLIClient.ReadOnly().RemoteURLs(path)
}

func (c *countingJJClient) Log(repo, revset string) ([]jj.LogEntry, error) {
	c.logs.Add(1)
	return c.CLIClient.Log(repo, revset)
}

func (c *countingJJClient) ListWorkspaces(repo string) ([]jj.Workspace, error) {
	c.listWorkspaces.Add(1)
	return c.CLIClient.ListWorkspaces(repo)
}

func (c *countingJJClient) NearestBookmark(workspacePath string) (string, error) {
	c.nearestBookmark.Add(1)
	return c.CLIClient.NearestBookmark(workspacePath)
}

// initBareBackedClone creates a colocated jj clone at <mainsDir>/<owner>/<repo>
// wired to a local bare origin with an initial "main" bookmark.
func initBareBackedClone(t *testing.T, root, mainsDir, owner, repo string) string {
	t.Helper()
	remote := filepath.Join(root, "remotes", owner, repo+".git")
	require.NoError(t, os.MkdirAll(remote, 0o755))
	out, err := exec.Command("git", "init", "--bare", "-q", remote).CombinedOutput()
	require.NoErrorf(t, err, "git init --bare: %s", out)

	repoPath := filepath.Join(mainsDir, owner, repo)
	require.NoError(t, os.MkdirAll(repoPath, 0o755))
	mustJJ(t, repoPath, "git", "init", "--colocate")
	mustJJ(t, repoPath, "config", "set", "--repo", "user.name", "wgo-test")
	mustJJ(t, repoPath, "config", "set", "--repo", "user.email", "wgo-test@example.com")
	mustJJ(t, repoPath, "describe", "-m", "initial")
	mustJJ(t, repoPath, "bookmark", "create", "main", "-r", "@")
	mustJJ(t, repoPath, "git", "remote", "add", "origin", remote)
	mustJJ(t, repoPath, "git", "push", "--bookmark", "main")
	mustJJ(t, repoPath, "new", "main")
	return repoPath
}

// TestLookupExistingCheckoutIsSublinearAcrossWorkspaces reproduces the
// multi-workspace lookup scenario: one base_dir at scan_depth=4 holding multiple
// clones and a dozen secondary workspaces of the target repo. Neither a miss
// nor a hit may scale with checkouts × workspaces.
func TestLookupExistingCheckoutIsSublinearAcrossWorkspaces(t *testing.T) {
	jjtest.RequireJJ(t)
	jjtest.SetIdentity(t)

	base := t.TempDir()
	mainsDir := filepath.Join(base, "mains")
	worktreesDir := filepath.Join(base, "worktrees")
	rigsDir := filepath.Join(base, "rigs")

	targetClone := initBareBackedClone(t, base, mainsDir, "opentdf", "tests")
	otherClone := initBareBackedClone(t, base, mainsDir, "other-org", "other")

	// Twelve secondary workspaces of opentdf/tests and three of other-org/other,
	// all at depth 3 under base so discovery sees every one of them.
	var targetWS6 string
	for i := 1; i <= 12; i++ {
		bm := fmt.Sprintf("feat-%02d", i)
		mustJJ(t, targetClone, "new", "main", "-m", bm)
		jjtest.Bookmark(t, targetClone, bm, "@")
		mustJJ(t, targetClone, "new", "main")

		// Use a truncated slug on feat-06 (like `wgo add` produces) so the
		// non-canonical lookup path is exercised too.
		dirSlug := bm
		if i == 6 {
			dirSlug = "truncated-06"
		}
		wsPath := filepath.Join(worktreesDir, dirSlug, "tests")
		require.NoError(t, os.MkdirAll(filepath.Dir(wsPath), 0o755))
		mustJJ(t, targetClone, "workspace", "add", "--name", bm, "-r", bm, wsPath)
		if i == 6 {
			targetWS6 = wsPath
		}
	}
	for i := 1; i <= 3; i++ {
		bm := fmt.Sprintf("other-%d", i)
		wsPath := filepath.Join(worktreesDir, bm, "other")
		require.NoError(t, os.MkdirAll(filepath.Dir(wsPath), 0o755))
		mustJJ(t, otherClone, "workspace", "add", "--name", bm, "-r", "main", wsPath)
	}

	cfg := &config.Config{
		Discovery: config.DiscoveryConfig{BaseDirs: []string{base}, ScanDepth: 4, ExcludePatterns: []string{"remotes"}},
		Worktree:  config.WorktreeConfig{MainsDir: mainsDir, WorktreesDir: worktreesDir},
		Rig:       config.RigConfig{Dir: rigsDir},
	}

	discovered, err := discovery.FromConfig(cfg).DiscoverAll()
	require.NoError(t, err)
	require.Len(t, discovered, 17, "expected 2 clones + 15 workspaces visible to discovery")

	c := newCountingJJ()

	// Miss: bookmark does not exist yet. Must collapse all 13 checkouts of
	// opentdf/tests to 1 main clone and all 4 checkouts of other-org/other to 1,
	// run 1 revset log on opentdf/tests, and return targetClone for reuse.
	prParsed := &gh.ParsedURL{Owner: "opentdf", Repo: "tests", Type: gh.URLTypePR, Identifier: "699"}
	wantBMs := workspaceBookmarkNames(prParsed, "brand-new-pr")
	canonical := canonicalWorktreePath(cfg, prParsed, "brand-new-pr")

	existing, clones := lookupExistingCheckout(c, cfg, "opentdf", "tests", wantBMs, canonical)
	assert.Empty(t, existing)
	assert.Equal(t, []string{targetClone}, clones)
	assert.Equal(t, int64(2), c.remoteURLs.Load(), "one RemoteURLs per unique main clone, never per secondary workspace")
	assert.Equal(t, int64(1), c.logs.Load(), "one revset log on the matching clone instead of one per workspace")
	assert.Equal(t, int64(0), c.listWorkspaces.Load(), "no workspace listing needed when no working copy matches")
	assert.Equal(t, int64(0), c.nearestBookmark.Load())

	// Hit at a non-canonical workspace path: finds targetWS6 directly from the
	// mains clone without walking discovery or probing other repos.
	c.reset()
	branchParsed := &gh.ParsedURL{Owner: "opentdf", Repo: "tests", Type: gh.URLTypeBranch, Identifier: "feat-06"}
	existing, clones = lookupExistingCheckout(c, cfg, "opentdf", "tests",
		[]string{"feat-06"}, canonicalWorktreePath(cfg, branchParsed, "feat-06"))
	assert.Equal(t, absResolved(targetWS6), absResolved(existing))
	assert.Equal(t, []string{targetClone}, clones)
	assert.Equal(t, int64(1), c.remoteURLs.Load())
	assert.Equal(t, int64(1), c.logs.Load())
	assert.Equal(t, int64(1), c.listWorkspaces.Load())
	assert.Equal(t, int64(0), c.nearestBookmark.Load())
}

// TestLookupExistingCheckoutFindsPRWorkspaceBelowScanDepth verifies both fixes
// for PR workspaces at <worktrees_dir>/pr-<N>-<slug>/<owner>/<repo>, which sit
// at depth 4 under base_dir and are omitted by discovery at scan_depth=4:
//   - `wgo to <PR-URL>` hits the canonical destination directly via stat.
//   - `wgo to owner/repo@<branch>` (whose canonical path is the depth-3 branch
//     layout) still finds the depth-4 PR workspace via the main clone's
//     workspace list.
func TestLookupExistingCheckoutFindsPRWorkspaceBelowScanDepth(t *testing.T) {
	jjtest.RequireJJ(t)
	jjtest.SetIdentity(t)

	base := t.TempDir()
	mainsDir := filepath.Join(base, "mains")
	worktreesDir := filepath.Join(base, "worktrees")
	clone := initBareBackedClone(t, base, mainsDir, "opentdf", "tests")

	const branch = "DSPX-5544-cross-sdk-partial-decrypt"
	pin := prPinBookmark(699, branch)
	mustJJ(t, clone, "new", "main", "-m", "pr 699 head")
	jjtest.Bookmark(t, clone, pin, "@")
	jjtest.Bookmark(t, clone, branch, "@")
	mustJJ(t, clone, "new", "main")

	cfg := &config.Config{
		Discovery: config.DiscoveryConfig{BaseDirs: []string{base}, ScanDepth: 4, ExcludePatterns: []string{"remotes"}},
		Worktree:  config.WorktreeConfig{MainsDir: mainsDir, WorktreesDir: worktreesDir},
	}

	prParsed := &gh.ParsedURL{Owner: "opentdf", Repo: "tests", Type: gh.URLTypePR, Identifier: "699"}
	prWT := canonicalWorktreePath(cfg, prParsed, branch)
	require.NoError(t, os.MkdirAll(filepath.Dir(prWT), 0o755))
	mustJJ(t, clone, "workspace", "add", "--name", pin, "-r", pin, prWT)

	// Confirm the precondition from the bug report: scan_depth=4 misses prWT.
	discovered, err := discovery.FromConfig(cfg).DiscoverAll()
	require.NoError(t, err)
	for _, r := range discovered {
		require.NotEqual(t, absResolved(prWT), absResolved(r.Path),
			"precondition: PR workspace at depth 4 should be below scan_depth=4")
	}

	c := newCountingJJ()

	// Repeat `wgo to <PR-URL>`: canonical stat hits without listing workspaces.
	got, _ := lookupExistingCheckout(c, cfg, "opentdf", "tests", workspaceBookmarkNames(prParsed, branch), prWT)
	assert.Equal(t, prWT, got)
	assert.Equal(t, int64(0), c.listWorkspaces.Load(), "canonical hit must not list all workspaces")

	// Branch lookup (`wgo to opentdf/tests@<branch>`): canonical branch path
	// does not exist, so lookup falls back to the main clone and still finds
	// the depth-4 PR workspace.
	c.reset()
	branchParsed := &gh.ParsedURL{Owner: "opentdf", Repo: "tests", Type: gh.URLTypeBranch, Identifier: branch}
	gotBranch := findExistingCheckoutForBranch(c, cfg, clone, "opentdf", "tests",
		[]string{branch}, canonicalWorktreePath(cfg, branchParsed, branch))
	assert.Equal(t, absResolved(prWT), absResolved(gotBranch))
}

// TestLookupExistingCheckoutBookmarkPreferenceAndSharedCommit covers two
// bookmark-matching subtleties:
//  1. When a divergent local branch workspace and a pinned PR workspace both
//     exist, the pin wins (matching workspaceBookmarkNames' preference order).
//  2. When a commit carries both a pin ("pr-7-zeta") and a branch sorting after
//     it alphabetically ("zeta"), looking up "zeta" alone still matches.
func TestLookupExistingCheckoutBookmarkPreferenceAndSharedCommit(t *testing.T) {
	jjtest.RequireJJ(t)
	jjtest.SetIdentity(t)

	t.Run("pin preferred over divergent head-ref workspace", func(t *testing.T) {
		base := t.TempDir()
		mainsDir := filepath.Join(base, "mains")
		worktreesDir := filepath.Join(base, "worktrees")
		clone := initBareBackedClone(t, base, mainsDir, "acme", "app")

		// Local divergent "feat" workspace.
		mustJJ(t, clone, "new", "main", "-m", "local feat")
		jjtest.Bookmark(t, clone, "feat", "@")
		localWS := filepath.Join(worktreesDir, "feat", "app")
		require.NoError(t, os.MkdirAll(filepath.Dir(localWS), 0o755))
		mustJJ(t, clone, "workspace", "add", "--name", "feat", "-r", "feat", localWS)

		// Separate pinned PR workspace at a non-canonical directory so both
		// compete inside findWorkspaceOnBookmark.
		mustJJ(t, clone, "new", "main", "-m", "pr 7 feat")
		jjtest.Bookmark(t, clone, "pr-7-feat", "@")
		mustJJ(t, clone, "new", "main")
		pinnedWS := filepath.Join(worktreesDir, "custom-pr-7", "app")
		require.NoError(t, os.MkdirAll(filepath.Dir(pinnedWS), 0o755))
		mustJJ(t, clone, "workspace", "add", "--name", "pr-7-feat", "-r", "pr-7-feat", pinnedWS)

		cfg := &config.Config{
			Discovery: config.DiscoveryConfig{BaseDirs: []string{base}, ScanDepth: 4, ExcludePatterns: []string{"remotes"}},
			Worktree:  config.WorktreeConfig{MainsDir: mainsDir, WorktreesDir: worktreesDir},
		}
		prParsed := &gh.ParsedURL{Owner: "acme", Repo: "app", Type: gh.URLTypePR, Identifier: "7"}
		got, err := findExistingCheckout(jj.NewCLI(), cfg, "acme", "app", workspaceBookmarkNames(prParsed, "feat"))
		require.NoError(t, err)
		assert.Equal(t, absResolved(pinnedWS), absResolved(got))
	})

	t.Run("shared commit with alphabetically earlier pin still matches branch", func(t *testing.T) {
		base := t.TempDir()
		mainsDir := filepath.Join(base, "mains")
		worktreesDir := filepath.Join(base, "worktrees")
		clone := initBareBackedClone(t, base, mainsDir, "acme", "app")

		// "pr-7-zeta" sorts before "zeta"; both point at the same commit.
		mustJJ(t, clone, "new", "main", "-m", "zeta work")
		jjtest.Bookmark(t, clone, "pr-7-zeta", "@")
		jjtest.Bookmark(t, clone, "zeta", "@")
		mustJJ(t, clone, "new", "main")

		cfg := &config.Config{
			Discovery: config.DiscoveryConfig{BaseDirs: []string{base}, ScanDepth: 4, ExcludePatterns: []string{"remotes"}},
			Worktree:  config.WorktreeConfig{MainsDir: mainsDir, WorktreesDir: worktreesDir},
		}
		branchParsed := &gh.ParsedURL{Owner: "acme", Repo: "app", Type: gh.URLTypeBranch, Identifier: "zeta"}
		zetaWS := canonicalWorktreePath(cfg, branchParsed, "zeta")
		require.NoError(t, os.MkdirAll(filepath.Dir(zetaWS), 0o755))
		mustJJ(t, clone, "workspace", "add", "--name", "zeta", "-r", "zeta", zetaWS)

		got, _ := lookupExistingCheckout(jj.NewCLI(), cfg, "acme", "app", []string{"zeta"}, zetaWS)
		assert.Equal(t, zetaWS, got)
	})
}

// TestLookupExistingCheckoutSkipsOrphansRigsAndWrongOwner guards the safety
// filters on both the canonical fast path and the workspace-list lookup:
//   - An orphaned workspace (directory deleted without `jj workspace forget`)
//     must not be returned.
//   - A checkout under rig.dir is invisible, while a user branch starting with
//     "rig-" under worktrees_dir is still found.
//   - A canonical <worktrees_dir>/<branch>/<repo> belonging to another owner
//     must not be returned for a different owner's repo of the same name.
func TestLookupExistingCheckoutSkipsOrphansRigsAndWrongOwner(t *testing.T) {
	jjtest.RequireJJ(t)
	jjtest.SetIdentity(t)

	base := t.TempDir()
	mainsDir := filepath.Join(base, "mains")
	worktreesDir := filepath.Join(base, "worktrees")
	rigsDir := filepath.Join(base, "rigs")

	cloneA := initBareBackedClone(t, base, mainsDir, "org-a", "service")
	cloneB := initBareBackedClone(t, base, mainsDir, "org-b", "service")

	cfg := &config.Config{
		Discovery: config.DiscoveryConfig{BaseDirs: []string{base}, ScanDepth: 5, ExcludePatterns: []string{"remotes"}},
		Worktree:  config.WorktreeConfig{MainsDir: mainsDir, WorktreesDir: worktreesDir},
		Rig:       config.RigConfig{Dir: rigsDir},
	}
	jjc := jj.NewCLI()

	// 1. Orphaned workspace on org-a/service: registered in jj, gone from disk.
	mustJJ(t, cloneA, "new", "main", "-m", "gone")
	jjtest.Bookmark(t, cloneA, "gone-branch", "@")
	mustJJ(t, cloneA, "new", "main")
	goneWS := filepath.Join(worktreesDir, "gone-branch", "service")
	require.NoError(t, os.MkdirAll(filepath.Dir(goneWS), 0o755))
	mustJJ(t, cloneA, "workspace", "add", "--name", "gone-branch", "-r", "gone-branch", goneWS)
	require.NoError(t, os.RemoveAll(goneWS))

	_, err := findExistingCheckout(jjc, cfg, "org-a", "service", []string{"gone-branch"})
	assert.Error(t, err, "deleted workspace directory must not be handed back as an existing checkout")

	// 2. Rig workspace under rigsDir is ignored, while a real "rig-feature"
	// branch workspace under worktreesDir is found.
	mustJJ(t, cloneA, "new", "main", "-m", "pinned in rig")
	jjtest.Bookmark(t, cloneA, "on-rig-commit", "@")
	mustJJ(t, cloneA, "new", "main")
	rigWS := filepath.Join(rigsDir, "dsp", "src", "service")
	require.NoError(t, os.MkdirAll(filepath.Dir(rigWS), 0o755))
	mustJJ(t, cloneA, "workspace", "add", "--name", "rig-dsp-11111111", "-r", "on-rig-commit", rigWS)

	_, err = findExistingCheckout(jjc, cfg, "org-a", "service", []string{"on-rig-commit"})
	assert.Error(t, err, "checkout inside rig.dir must stay invisible to `wgo to`")

	mustJJ(t, cloneA, "new", "main", "-m", "real rig-prefixed feature")
	jjtest.Bookmark(t, cloneA, "rig-feature", "@")
	mustJJ(t, cloneA, "new", "main")
	rigFeatureWS := filepath.Join(worktreesDir, "rig-feature", "service")
	require.NoError(t, os.MkdirAll(filepath.Dir(rigFeatureWS), 0o755))
	mustJJ(t, cloneA, "workspace", "add", "--name", "rig-feature", "-r", "rig-feature", rigFeatureWS)

	got, err := findExistingCheckout(jjc, cfg, "org-a", "service", []string{"rig-feature"})
	require.NoError(t, err)
	assert.Equal(t, absResolved(rigFeatureWS), absResolved(got))

	// 3. Owner collision at <worktrees_dir>/shared-branch/service: owned by
	// org-b, queried for org-a.
	mustJJ(t, cloneB, "new", "main", "-m", "org-b shared")
	jjtest.Bookmark(t, cloneB, "shared-branch", "@")
	mustJJ(t, cloneB, "new", "main")
	sharedWS := filepath.Join(worktreesDir, "shared-branch", "service")
	require.NoError(t, os.MkdirAll(filepath.Dir(sharedWS), 0o755))
	mustJJ(t, cloneB, "workspace", "add", "--name", "shared-branch", "-r", "shared-branch", sharedWS)

	parsedA := &gh.ParsedURL{Owner: "org-a", Repo: "service", Type: gh.URLTypeBranch, Identifier: "shared-branch"}
	gotCollision, clonesA := lookupExistingCheckout(jjc, cfg, "org-a", "service",
		[]string{"shared-branch"}, canonicalWorktreePath(cfg, parsedA, "shared-branch"))
	assert.Empty(t, gotCollision, "must not hand back org-b's workspace for org-a")
	assert.Equal(t, []string{cloneA}, clonesA)
}

// TestRunToBranchFetchesOnlyTargetAndTrunk verifies that checking out a branch
// from origin brings down the requested branch without importing unrelated
// remote branches.
func TestRunToBranchFetchesOnlyTargetAndTrunk(t *testing.T) {
	f := newMainsFixture(t)

	// Push two new branches from a separate producer clone to the shared bare
	// remote so f.RepoPath knows neither of them yet.
	remote := filepath.Join(filepath.Dir(f.Cfg.Worktree.MainsDir), "remotes", testOwner, testRepo+".git")
	producer := filepath.Join(t.TempDir(), "producer")
	mustJJ(t, filepath.Dir(producer), "git", "clone", "--colocate", remote, producer)
	mustJJ(t, producer, "config", "set", "--repo", "user.name", "wgo-test")
	mustJJ(t, producer, "config", "set", "--repo", "user.email", "wgo-test@example.com")

	mustJJ(t, producer, "new", "main@origin", "-m", "wanted work")
	jjtest.Bookmark(t, producer, "wanted", "@")
	mustJJ(t, producer, "git", "push", "--bookmark", "wanted")

	mustJJ(t, producer, "new", "main@origin", "-m", "unrelated noise")
	jjtest.Bookmark(t, producer, "unrelated-noise", "@")
	mustJJ(t, producer, "git", "push", "--bookmark", "unrelated-noise")

	captureStdout(t, func() {
		require.NoError(t, runToBranch(f.JJ, f.Cfg, branchURL("wanted")))
	})

	wantedOK, err := bookmarkExists(f.JJ, f.RepoPath, "wanted")
	require.NoError(t, err)
	assert.True(t, wantedOK, "target branch should have been fetched")

	noiseOK, err := bookmarkExists(f.JJ, f.RepoPath, "unrelated-noise")
	require.NoError(t, err)
	assert.False(t, noiseOK, "unrelated remote branch must not be fetched by `wgo to`")
}
