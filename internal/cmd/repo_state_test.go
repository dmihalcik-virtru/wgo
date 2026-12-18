package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/jjtest"
	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAddAnnotationNormalizesSecondaryWorktreeToMainRoot(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "base", map[string]string{"a.txt": "1\n"})
	ws := jjtest.NewWorkspace(t, repo, "feat-ws")
	require.NoError(t, c.BookmarkCreate(ws, "gh-157-feature", "@"))

	st := store.NewWithDir(t.TempDir())
	mainRoot, err := resolveMainRepo(c, repo)
	require.NoError(t, err)

	// Pre-populate a spec annotation on the main clone (as `wgo add` / `wgo spec` do).
	require.NoError(t, st.MutateState(func(s *store.State) (bool, error) {
		s.SetSpec(mainRoot, "gh-157-feature", "spec/gh-157.md", "draft")
		return true, nil
	}))

	// Invoke `wgo plan add` from a subdirectory inside the secondary worktree.
	subDir := filepath.Join(ws, "pkg")
	require.NoError(t, os.MkdirAll(subDir, 0o755))
	_, branch, err := addAnnotationWith(c, st, subDir, "fix state tracking")
	require.NoError(t, err)
	assert.Equal(t, "gh-157-feature", branch)

	state, err := st.LoadState()
	require.NoError(t, err)
	require.Len(t, state.Repos, 1)
	assert.NotNil(t, state.GetRepo(mainRoot))
	assert.Nil(t, state.GetRepo(ws))
	assert.Nil(t, state.GetRepo(subDir))

	// Both Purpose and SpecPath live on the same canonical MainWorkspaceRoot key.
	ann := state.GetAnnotation(mainRoot, "gh-157-feature")
	require.NotNil(t, ann)
	assert.Equal(t, "fix state tracking", ann.Purpose)
	assert.Equal(t, "spec/gh-157.md", ann.SpecPath)
	assert.Equal(t, "draft", ann.SpecState)
	assert.Nil(t, state.GetAnnotation(ws, "gh-157-feature"))
}

func TestRecordJoinedWorkspaceNormalizesAndReadsLegacyAnnotations(t *testing.T) {
	srcRepo, c := jjtest.NewRepo(t)
	srcWS := jjtest.NewWorkspace(t, srcRepo, "src-ws")
	dstRepo, _ := jjtest.NewRepo(t)
	dstWS := jjtest.NewWorkspace(t, dstRepo, "dst-ws")

	st := store.NewWithDir(t.TempDir())
	// Seed a legacy annotation keyed by srcWS (not srcRepo).
	require.NoError(t, st.MutateState(func(s *store.State) (bool, error) {
		s.AddAnnotation(srcWS, "gh-157-feature", "legacy source purpose")
		return true, nil
	}))

	reason, err := recordJoinedWorkspace(c, st, srcWS, dstWS, "gh-157-feature")
	require.NoError(t, err)
	assert.Equal(t, "legacy source purpose", reason)

	dstMain, err := resolveMainRepo(c, dstRepo)
	require.NoError(t, err)

	state, err := st.LoadState()
	require.NoError(t, err)
	require.Len(t, state.Repos, 1)
	assert.NotNil(t, state.GetRepo(dstMain))
	assert.Nil(t, state.GetRepo(dstWS))

	ann := state.GetAnnotation(dstMain, "gh-157-feature")
	require.NotNil(t, ann)
	assert.Equal(t, "legacy source purpose", ann.Purpose)
	assert.Nil(t, state.GetAnnotation(dstWS, "gh-157-feature"))
}

func TestDiscoverMainReposDeduplicatesCoversMainsDirAndExcludesRigs(t *testing.T) {
	jjtest.RequireJJ(t)
	jjtest.SetIdentity(t)

	baseDir := t.TempDir()
	mainsDir := t.TempDir()
	rigsDir := filepath.Join(baseDir, "rigs")

	// Main clone under baseDir with two secondary workspaces under baseDir.
	repo1 := filepath.Join(baseDir, "org", "repo1")
	require.NoError(t, os.MkdirAll(repo1, 0o755))
	mustJJ(t, repo1, "git", "init", "--colocate")
	ws1 := filepath.Join(baseDir, "worktrees", "ws-1", "repo1")
	ws2 := filepath.Join(baseDir, "worktrees", "ws-2", "repo1")
	require.NoError(t, os.MkdirAll(filepath.Dir(ws1), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(ws2), 0o755))
	mustJJ(t, repo1, "workspace", "add", "--name", "ws-1", ws1)
	mustJJ(t, repo1, "workspace", "add", "--name", "ws-2", ws2)

	// Main clone under a separate worktree.mains_dir outside discovery.base_dirs.
	repo2 := filepath.Join(mainsDir, "org", "repo2")
	require.NoError(t, os.MkdirAll(repo2, 0o755))
	mustJJ(t, repo2, "git", "init", "--colocate")

	// Rig checkout under rig.dir must be excluded.
	rigCheckout := filepath.Join(rigsDir, "demo", "src", "repo3")
	require.NoError(t, os.MkdirAll(rigCheckout, 0o755))
	mustJJ(t, rigCheckout, "git", "init", "--colocate")

	cfg := &config.Config{
		Discovery: config.DiscoveryConfig{
			BaseDirs:  []string{baseDir},
			ScanDepth: 5,
		},
		Worktree: config.WorktreeConfig{
			MainsDir: mainsDir,
		},
		Rig: config.RigConfig{
			Dir: rigsDir,
		},
	}

	got := discoverMainRepos(cfg, jj.NewCLI())
	require.Len(t, got, 2)

	gotCanon := []string{canonicalPath(got[0]), canonicalPath(got[1])}
	assert.ElementsMatch(t, []string{canonicalPath(repo1), canonicalPath(repo2)}, gotCanon)
}

func TestSyncTargetReposUsesDiscoveryOrExplicitRepo(t *testing.T) {
	jjtest.RequireJJ(t)
	jjtest.SetIdentity(t)

	baseDir := t.TempDir()
	repo := filepath.Join(baseDir, "repo")
	require.NoError(t, os.MkdirAll(repo, 0o755))
	mustJJ(t, repo, "git", "init", "--colocate")

	cfg := &config.Config{
		Discovery: config.DiscoveryConfig{
			BaseDirs:  []string{baseDir},
			ScanDepth: 3,
		},
	}
	c := jj.NewCLI()

	discovered := syncTargetRepos(cfg, c, "")
	require.Len(t, discovered, 1)
	assert.Equal(t, canonicalPath(repo), canonicalPath(discovered[0]))

	explicit := syncTargetRepos(cfg, c, "/explicit/repo")
	assert.Equal(t, []string{"/explicit/repo"}, explicit)
}

func TestSpecRootsAllReposUsesDiscoveryAndFallsBackToCurrent(t *testing.T) {
	jjtest.RequireJJ(t)
	jjtest.SetIdentity(t)

	baseDir := t.TempDir()
	repo := filepath.Join(baseDir, "repo")
	require.NoError(t, os.MkdirAll(repo, 0o755))
	mustJJ(t, repo, "git", "init", "--colocate")

	cfg := &config.Config{
		Discovery: config.DiscoveryConfig{
			BaseDirs:  []string{baseDir},
			ScanDepth: 3,
		},
	}
	c := jj.NewCLI()

	// Without --all-repos, returns currentRoot only.
	single, err := specRootsWith(cfg, c, false, func() (string, error) { return "/current/repo", nil })
	require.NoError(t, err)
	assert.Equal(t, []string{"/current/repo"}, single)

	// With --all-repos, returns discovered main repos.
	all, err := specRootsWith(cfg, c, true, func() (string, error) { return "/current/repo", nil })
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, canonicalPath(repo), canonicalPath(all[0]))

	// With --all-repos and empty discovery, falls back to currentRoot.
	emptyCfg := &config.Config{
		Discovery: config.DiscoveryConfig{
			BaseDirs:  []string{t.TempDir()},
			ScanDepth: 3,
		},
	}
	fallback, err := specRootsWith(emptyCfg, c, true, func() (string, error) { return "/current/repo", nil })
	require.NoError(t, err)
	assert.Equal(t, []string{"/current/repo"}, fallback)
}
