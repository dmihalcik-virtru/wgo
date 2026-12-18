package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/cleanup"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/jjtest"
	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func workspaceNames(t *testing.T, c *jj.CLIClient, repo string) []string {
	t.Helper()
	wss, err := c.ListWorkspaces(repo)
	require.NoError(t, err)
	var names []string
	for _, w := range wss {
		names = append(names, w.Name)
	}
	return names
}

func orphanCandidate(repo, name, path string) cleanup.Candidate {
	return cleanup.Candidate{Kind: cleanup.KindOrphanWorkspace, RepoPath: repo, WorkspaceName: name, Path: path}
}

// Every gone workspace has an empty path, so looking the name up by path
// forgot whichever gone workspace jj listed first. Removal must forget the
// one that was chosen.
func TestExecuteRemoval_OrphanForgetsByName(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	require.NoError(t, os.RemoveAll(jjtest.NewWorkspace(t, repo, "alpha")))
	require.NoError(t, os.RemoveAll(jjtest.NewWorkspace(t, repo, "beta")))

	require.NoError(t, executeRemoval(orphanCandidate(repo, "beta", ""), c, nil, nil))

	names := workspaceNames(t, c, repo)
	assert.Contains(t, names, "alpha")
	assert.NotContains(t, names, "beta")
}

// A root that lost its .jj directory may hold files that matter; removal
// forgets the workspace and leaves the directory alone.
func TestExecuteRemoval_OrphanKeepsDirectory(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	ws := jjtest.NewWorkspace(t, repo, "nojj")
	require.NoError(t, os.RemoveAll(filepath.Join(ws, ".jj")))
	notes := filepath.Join(ws, "notes.txt")
	require.NoError(t, os.WriteFile(notes, []byte("keep\n"), 0o644))

	require.NoError(t, executeRemoval(orphanCandidate(repo, "nojj", ws), c, nil, nil))

	assert.NotContains(t, workspaceNames(t, c, repo), "nojj")
	assert.FileExists(t, notes)
}

// A workspace that is whole again by the time the user answers the prompt is
// not forgotten.
func TestExecuteRemoval_OrphanThatCameBack(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	ws := jjtest.NewWorkspace(t, repo, "back")

	err := executeRemoval(orphanCandidate(repo, "back", ws), c, nil, nil)
	require.Error(t, err)
	var skip *skipRemoval
	assert.True(t, errors.As(err, &skip))
	assert.Contains(t, err.Error(), "is back")
	assert.Contains(t, workspaceNames(t, c, repo), "back")
}

func TestExecuteRemoval_OrphanAlreadyForgotten(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	err := executeRemoval(orphanCandidate(repo, "gone", ""), c, nil, nil)
	var skip *skipRemoval
	require.ErrorAs(t, err, &skip)
	assert.Contains(t, skip.why, "already forgotten")
}

func TestExecuteRemoval_OrphanBookmarkWorkspaceCameBack(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	ws := jjtest.NewWorkspace(t, repo, "back")
	workspaces, err := c.ListWorkspaces(repo)
	require.NoError(t, err)
	var commitID string
	for _, w := range workspaces {
		if w.Name == "back" {
			commitID = w.CommitID
		}
	}
	require.NotEmpty(t, commitID)
	require.NoError(t, c.BookmarkCreate(repo, "feature", commitID))
	bookmark := cleanup.Candidate{
		Kind:           cleanup.KindLocalBranch,
		RepoPath:       repo,
		Branch:         "feature",
		OrphanCommitID: commitID,
	}

	// The scan saw an orphan and offered its bookmark. Restore the directory
	// before the execution pass, as can happen while clean waits for input.
	holding := filepath.Join(t.TempDir(), "holding")
	require.NoError(t, os.Rename(ws, holding))
	require.NoError(t, recheckOrphanBookmark(bookmark, c))
	require.NoError(t, os.Rename(holding, ws))

	err = executeRemoval(bookmark, c, nil, nil)
	var skip *skipRemoval
	require.ErrorAs(t, err, &skip)
	assert.Contains(t, skip.why, "live workspace")
	assert.Contains(t, workspaceNames(t, c, repo), "back")
	bms, err := c.BookmarkList(repo, jj.BookmarkListOpts{Local: true})
	require.NoError(t, err)
	found := false
	for _, bm := range bms {
		if bm.Name == "feature" && bm.CommitID == commitID && bm.Present {
			found = true
		}
	}
	assert.True(t, found, "the live workspace's bookmark must remain")
}

// Forgetting a workspace must not lose edits in its working-copy commit: jj
// keeps a non-empty one visible after the workspace is gone.
func TestExecuteRemoval_OrphanKeepsWorkingCopyChange(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	ws := jjtest.NewWorkspace(t, repo, "edits")
	require.NoError(t, os.WriteFile(filepath.Join(ws, "wip.txt"), []byte("wip\n"), 0o644))
	cur, err := c.CurrentChange(ws) // snapshots wip.txt into @
	require.NoError(t, err)
	require.False(t, cur.Empty, "wip.txt should be in the working-copy change")
	require.NoError(t, os.RemoveAll(ws))

	require.NoError(t, executeRemoval(orphanCandidate(repo, "edits", ""), c, nil, nil))

	assert.NotContains(t, workspaceNames(t, c, repo), "edits")
	got, err := c.Log(repo, cur.ChangeID)
	require.NoError(t, err, "the working-copy change should still resolve")
	require.Len(t, got, 1)
	assert.False(t, got[0].Empty)
}

// --worktrees covers orphans too: they are still workspaces.
func TestCleanWorktreesFilterIncludesOrphans(t *testing.T) {
	cands := []cleanup.Candidate{
		{Kind: cleanup.KindWorktree},
		{Kind: cleanup.KindOrphanWorkspace},
		{Kind: cleanup.KindLocalBranch},
	}
	got := cleanup.FilterKinds(cands, worktreeKinds...)
	require.Len(t, got, 2)
}

func TestApplyStateUntracksWorktreeAndOrphanPreserveMainClone(t *testing.T) {
	repo, _ := jjtest.NewRepo(t)
	ws := jjtest.NewWorkspace(t, repo, "feat-1")
	orphan := jjtest.NewWorkspace(t, repo, "orphan-1")
	require.NoError(t, os.RemoveAll(filepath.Join(orphan, ".jj")))

	state := store.NewState()
	state.AddRepo(repo, "git@github.com:org/repo.git")
	state.AddAnnotation(repo, "keep", "main annotation")
	state.AddRepo(ws, "")
	state.AddAnnotation(ws, "feat-1", "legacy wt annotation")
	state.AddRepo(orphan, "")

	wtUntrack, ok := buildStateUntrack(cleanup.Candidate{
		Kind:     cleanup.KindWorktree,
		RepoPath: repo,
		Path:     ws,
	})
	require.True(t, ok)

	orphanUntrack, ok := buildStateUntrack(cleanup.Candidate{
		Kind:     cleanup.KindOrphanWorkspace,
		RepoPath: repo,
		Path:     orphan,
	})
	require.True(t, ok)

	// Guard: even if a worktree candidate somehow names the main repo path,
	// applyStateUntracks must never untrack the main clone.
	badUntrack, ok := buildStateUntrack(cleanup.Candidate{
		Kind:     cleanup.KindWorktree,
		RepoPath: repo,
		Path:     repo,
	})
	require.True(t, ok)

	// Simulate ws already deleted on disk before applyStateUntracks runs.
	require.NoError(t, os.RemoveAll(ws))

	changed := applyStateUntracks(state, []stateUntrack{wtUntrack, orphanUntrack, badUntrack})
	assert.True(t, changed)
	assert.NotNil(t, state.GetRepo(repo), "main clone must remain tracked")
	assert.NotNil(t, state.GetAnnotation(repo, "keep"), "main clone annotations must remain")
	assert.Nil(t, state.GetRepo(ws), "removed worktree legacy entry must be untracked")
	assert.Nil(t, state.GetAnnotation(ws, "feat-1"), "removed worktree legacy annotations must be cleaned")
	assert.Nil(t, state.GetRepo(orphan), "forgotten orphan legacy entry must be untracked")

	// Re-running on clean state reports no changes.
	assert.False(t, applyStateUntracks(state, []stateUntrack{wtUntrack, orphanUntrack}))
}

func TestApplyStateUntracksFullRepo(t *testing.T) {
	repo, _ := jjtest.NewRepo(t)
	state := store.NewState()
	state.AddRepo(repo, "git@github.com:org/repo.git")
	state.AddAnnotation(repo, "main", "purpose")

	u, ok := buildStateUntrack(cleanup.Candidate{
		Kind:     cleanup.KindRepo,
		RepoPath: repo,
		Path:     repo,
	})
	require.True(t, ok)

	changed := applyStateUntracks(state, []stateUntrack{u})
	assert.True(t, changed)
	assert.Nil(t, state.GetRepo(repo))
	assert.Nil(t, state.GetAnnotation(repo, "main"))
}
