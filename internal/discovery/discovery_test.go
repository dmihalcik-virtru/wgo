package discovery

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setupJJRepo initializes a fresh jj repo in dir. Tests are skipped if jj is
// not on PATH (CI must install it).
func setupJJRepo(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("jj"); err != nil {
		t.Skip("jj binary not found on PATH; skipping discovery test")
	}
	cmd := exec.Command("jj", "git", "init", "--colocate")
	cmd.Dir = dir
	require.NoError(t, cmd.Run(), "failed to initialize jj repo")
}

func TestDiscoveryBasic(t *testing.T) {
	tmpDir := t.TempDir()

	repoDir := filepath.Join(tmpDir, "repo1")
	require.NoError(t, os.MkdirAll(repoDir, 0o755))
	setupJJRepo(t, repoDir)

	discovery := New([]string{tmpDir}, 2, []string{})
	repos, err := discovery.DiscoverAll()
	require.NoError(t, err, "DiscoverAll failed")

	require.Len(t, repos, 1)
	assert.Equal(t, "repo1", repos[0].Name)
	assert.False(t, repos[0].IsWorktree)
}

func TestDiscoveryMultipleRepos(t *testing.T) {
	tmpDir := t.TempDir()

	for i := 1; i <= 3; i++ {
		repoDir := filepath.Join(tmpDir, "repo"+string(rune(48+i)))
		require.NoError(t, os.MkdirAll(repoDir, 0o755))
		setupJJRepo(t, repoDir)
	}

	discovery := New([]string{tmpDir}, 2, []string{})
	repos, err := discovery.DiscoverAll()
	require.NoError(t, err, "DiscoverAll failed")

	assert.Len(t, repos, 3)
}

func TestDiscoveryScanDepth(t *testing.T) {
	tmpDir := t.TempDir()

	nestedDir := filepath.Join(tmpDir, "level1", "level2", "level3")
	require.NoError(t, os.MkdirAll(nestedDir, 0o755))
	setupJJRepo(t, nestedDir)

	discovery := New([]string{tmpDir}, 2, []string{})
	repos, err := discovery.DiscoverAll()
	require.NoError(t, err, "DiscoverAll failed")
	assert.Empty(t, repos, "expected 0 repos with depth 2")

	discovery = New([]string{tmpDir}, 4, []string{})
	repos, err = discovery.DiscoverAll()
	require.NoError(t, err, "DiscoverAll failed")
	assert.Len(t, repos, 1, "expected 1 repo with depth 4")
}

// A repo may legitimately be named with a leading dot — ".github" is the
// common one — so the hidden-directory rule must not swallow it, while still
// keeping ordinary dot directories out of the walk.
func TestDiscoveryDotNamedRepo(t *testing.T) {
	tmpDir := t.TempDir()

	repoDir := filepath.Join(tmpDir, "owner", ".github")
	require.NoError(t, os.MkdirAll(repoDir, 0o755))
	setupJJRepo(t, repoDir)

	// A plain hidden directory next to it stays invisible, repo inside or not.
	cacheRepo := filepath.Join(tmpDir, ".cache", "something")
	require.NoError(t, os.MkdirAll(cacheRepo, 0o755))
	setupJJRepo(t, cacheRepo)

	discovery := New([]string{tmpDir}, 4, []string{})
	repos, err := discovery.DiscoverAll()
	require.NoError(t, err, "DiscoverAll failed")

	require.Len(t, repos, 1)
	assert.Equal(t, ".github", repos[0].Name)
	assert.Equal(t, repoDir, repos[0].Path)
}

func TestDiscoveryExcludePatterns(t *testing.T) {
	tmpDir := t.TempDir()

	repoDir1 := filepath.Join(tmpDir, "included")
	require.NoError(t, os.MkdirAll(repoDir1, 0o755))
	setupJJRepo(t, repoDir1)

	excludedDir := filepath.Join(tmpDir, "node_modules")
	repoDir2 := filepath.Join(excludedDir, "package")
	require.NoError(t, os.MkdirAll(repoDir2, 0o755))
	setupJJRepo(t, repoDir2)

	discovery := New([]string{tmpDir}, 3, []string{"node_modules"})
	repos, err := discovery.DiscoverAll()
	require.NoError(t, err, "DiscoverAll failed")

	require.Len(t, repos, 1, "expected 1 repo (excluded node_modules)")
	assert.Equal(t, "included", repos[0].Name)
}

func TestExcludeRoots(t *testing.T) {
	tmpDir := t.TempDir()

	repoDir := filepath.Join(tmpDir, "mains", "acme", "widget")
	require.NoError(t, os.MkdirAll(repoDir, 0o755))
	setupJJRepo(t, repoDir)

	// A rig holds several pinned checkouts of the same repo. Every one of them
	// is a jj workspace on disk, so without the exclusion they all show up.
	rigDir := filepath.Join(tmpDir, "rigs")
	for _, pin := range []string{"widget-v1.0.0", "widget-v2.0.0"} {
		src := filepath.Join(rigDir, "acme-1.0", "src", pin)
		require.NoError(t, os.MkdirAll(src, 0o755))
		setupJJRepo(t, src)
	}

	repos, err := New([]string{tmpDir}, 6, nil).DiscoverAll()
	require.NoError(t, err)
	assert.Len(t, repos, 3, "without ExcludeRoots the rig checkouts are discovered")

	repos, err = New([]string{tmpDir}, 6, nil, ExcludeRoots(rigDir)).DiscoverAll()
	require.NoError(t, err)
	require.Len(t, repos, 1)
	assert.Equal(t, repoDir, repos[0].Path)
}

// ExcludeRoots must not behave like excludePatterns, which is a substring match
// on a path component and would also hide a repo merely named "rigsomething".
func TestExcludeRootsIsNotASubstringMatch(t *testing.T) {
	tmpDir := t.TempDir()

	sibling := filepath.Join(tmpDir, "rigsomething")
	require.NoError(t, os.MkdirAll(sibling, 0o755))
	setupJJRepo(t, sibling)

	rigDir := filepath.Join(tmpDir, "rigs")
	require.NoError(t, os.MkdirAll(rigDir, 0o755))

	repos, err := New([]string{tmpDir}, 3, nil, ExcludeRoots(rigDir)).DiscoverAll()
	require.NoError(t, err)
	require.Len(t, repos, 1)
	assert.Equal(t, "rigsomething", repos[0].Name)

	// The substring-matching mechanism, for contrast.
	repos, err = New([]string{tmpDir}, 3, []string{"rigs"}).DiscoverAll()
	require.NoError(t, err)
	assert.Empty(t, repos, "excludePatterns hides the sibling too; that is why ExcludeRoots exists")
}

// A base dir that is itself excluded must be skipped without being walked.
func TestExcludeRootsCoversBaseDir(t *testing.T) {
	tmpDir := t.TempDir()

	repoDir := filepath.Join(tmpDir, "repo")
	require.NoError(t, os.MkdirAll(repoDir, 0o755))
	setupJJRepo(t, repoDir)

	repos, err := New([]string{tmpDir}, 3, nil, ExcludeRoots(tmpDir+string(filepath.Separator))).DiscoverAll()
	require.NoError(t, err)
	assert.Empty(t, repos)
}

func TestExcludeRootsIgnoresBlanks(t *testing.T) {
	tmpDir := t.TempDir()

	repoDir := filepath.Join(tmpDir, "repo")
	require.NoError(t, os.MkdirAll(repoDir, 0o755))
	setupJJRepo(t, repoDir)

	// An unset rig.dir must not be cleaned to "." and swallow everything.
	repos, err := New([]string{tmpDir}, 3, nil, ExcludeRoots("", "  ")).DiscoverAll()
	require.NoError(t, err)
	assert.Len(t, repos, 1)
}

func TestFromConfigExcludesRigDir(t *testing.T) {
	tmpDir := t.TempDir()

	repoDir := filepath.Join(tmpDir, "repo")
	require.NoError(t, os.MkdirAll(repoDir, 0o755))
	setupJJRepo(t, repoDir)

	rigCheckout := filepath.Join(tmpDir, "rigs", "demo", "src", "repo-v1.0.0")
	require.NoError(t, os.MkdirAll(rigCheckout, 0o755))
	setupJJRepo(t, rigCheckout)

	cfg := &config.Config{}
	cfg.Discovery.BaseDirs = []string{tmpDir}
	cfg.Discovery.ScanDepth = 6
	cfg.Rig.Dir = filepath.Join(tmpDir, "rigs")

	repos, err := FromConfig(cfg).DiscoverAll()
	require.NoError(t, err)
	require.Len(t, repos, 1)
	assert.Equal(t, repoDir, repos[0].Path)
}

func TestIsRepo(t *testing.T) {
	tmpDir := t.TempDir()

	repoDir := filepath.Join(tmpDir, "repo")
	require.NoError(t, os.MkdirAll(repoDir, 0o755))
	setupJJRepo(t, repoDir)

	assert.True(t, IsRepo(repoDir), "expected IsRepo to return true for jj directory")

	nonRepoDir := filepath.Join(tmpDir, "nonrepo")
	require.NoError(t, os.MkdirAll(nonRepoDir, 0o755))
	assert.False(t, IsRepo(nonRepoDir), "expected IsRepo to return false for non-jj directory")
}

func TestMultipleBaseDirs(t *testing.T) {
	tmpDir1 := t.TempDir()
	tmpDir2 := t.TempDir()

	repoDir1 := filepath.Join(tmpDir1, "repo1")
	require.NoError(t, os.MkdirAll(repoDir1, 0o755))
	setupJJRepo(t, repoDir1)

	repoDir2 := filepath.Join(tmpDir2, "repo2")
	require.NoError(t, os.MkdirAll(repoDir2, 0o755))
	setupJJRepo(t, repoDir2)

	discovery := New([]string{tmpDir1, tmpDir2}, 2, []string{})
	repos, err := discovery.DiscoverAll()
	require.NoError(t, err, "DiscoverAll failed")

	assert.Len(t, repos, 2)
}

func TestDiscoverySecondaryWorkspace(t *testing.T) {
	if _, err := exec.LookPath("jj"); err != nil {
		t.Skip("jj binary not found on PATH; skipping")
	}
	tmpDir := t.TempDir()

	mainDir := filepath.Join(tmpDir, "main")
	require.NoError(t, os.MkdirAll(mainDir, 0o755))
	setupJJRepo(t, mainDir)

	// Add a secondary workspace at <tmpDir>/secondary.
	addWS := exec.Command("jj", "workspace", "add", "--name", "secondary", filepath.Join(tmpDir, "secondary"))
	addWS.Dir = mainDir
	require.NoError(t, addWS.Run(), "failed to add secondary workspace")

	discovery := New([]string{tmpDir}, 3, []string{})
	repos, err := discovery.DiscoverAll()
	require.NoError(t, err, "DiscoverAll failed")
	require.Len(t, repos, 2)

	var main, secondary DiscoveredRepo
	for _, r := range repos {
		if r.IsWorktree {
			secondary = r
		} else {
			main = r
		}
	}
	assert.Equal(t, "main", main.Name)
	assert.Equal(t, "secondary", secondary.Name)
	assert.Equal(t, mainDir, secondary.MainRepoPath)
	assert.Equal(t, mainDir, main.MainRepo())
	assert.Equal(t, mainDir, secondary.MainRepo())
}
