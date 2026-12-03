package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/virtru/wgo/internal/jjtest"
	"github.com/virtru/wgo/internal/store"
)

func TestTrackRepositoryNormalizesSecondaryWorktreeToMainRoot(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	ws := jjtest.NewWorkspace(t, repo, "feat-ws")
	subDir := filepath.Join(ws, "nested", "dir")
	require.NoError(t, os.MkdirAll(subDir, 0o755))

	st := store.NewWithDir(t.TempDir())
	repoName, mainRoot, err := trackRepositoryWith(c, st, subDir)
	require.NoError(t, err)
	assert.Equal(t, filepath.Base(repo), repoName)
	assert.Equal(t, canonicalPath(repo), canonicalPath(mainRoot))

	state, err := st.LoadState()
	require.NoError(t, err)
	require.Len(t, state.Repos, 1)
	assert.NotNil(t, state.GetRepo(mainRoot))
	assert.Nil(t, state.GetRepo(ws))
	assert.Nil(t, state.GetRepo(subDir))
}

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

func TestTrackedMainReposDeduplicatesAndSkipsMissing(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	ws1 := jjtest.NewWorkspace(t, repo, "ws-1")
	ws2 := jjtest.NewWorkspace(t, repo, "ws-2")

	state := store.NewState()
	state.AddRepo(ws1, "")
	state.AddRepo(ws2, "")
	state.AddRepo(repo, "")
	state.AddRepo(filepath.Join(t.TempDir(), "deleted-worktree"), "")

	got := trackedMainRepos(c, state)
	require.Len(t, got, 1)
	assert.Equal(t, canonicalPath(repo), canonicalPath(got[0]))
}
