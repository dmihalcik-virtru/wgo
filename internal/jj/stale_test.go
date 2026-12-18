package jj_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/jjtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckWorkingCopyStale_FreshDirtyAndStale(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "base", map[string]string{"base.txt": "base\n"})

	ws := jjtest.NewWorkspace(t, repo, "feat")
	jjtest.Commit(t, ws, "feature", map[string]string{"feat.txt": "v1\n"})

	// 1. Fresh workspace is not stale.
	headOp, err := c.CurrentOpID(repo)
	require.NoError(t, err)
	st, err := c.CheckWorkingCopyStale(ws, "", headOp)
	require.NoError(t, err)
	assert.False(t, st.Stale)
	assert.Equal(t, headOp, st.OperationID)

	// 2. Dirty workspace with an unsnapshotted file is not stale and must not
	// be snapshotted (operation log stays untouched).
	require.NoError(t, os.WriteFile(filepath.Join(ws, "dirty.txt"), []byte("unsnapshotted\n"), 0o644))
	opBeforeDirtyCheck, err := c.CurrentOpID(repo)
	require.NoError(t, err)

	st, err = c.CheckWorkingCopyStale(ws, "", "")
	require.NoError(t, err)
	assert.False(t, st.Stale)

	opAfterDirtyCheck, err := c.CurrentOpID(repo)
	require.NoError(t, err)
	assert.Equal(t, opBeforeDirtyCheck, opAfterDirtyCheck, "CheckWorkingCopyStale must never snapshot dirty working copies")

	// 3. Rewriting ws's parent from main repo makes ws stale; CheckWorkingCopyStale
	// detects it without snapshotting or advancing the operation log.
	require.NoError(t, os.Remove(filepath.Join(ws, "dirty.txt")))
	abandon := exec.Command("jj", "abandon", "feat@-")
	abandon.Dir = repo
	out, err := abandon.CombinedOutput()
	require.NoError(t, err, "jj abandon failed: %s", string(out))

	// Verify jj itself agrees ws is stale.
	_, liveErr := c.CurrentChange(ws)
	require.Error(t, liveErr)
	require.Contains(t, liveErr.Error(), "working copy is stale")

	opBeforeStaleCheck, err := c.CurrentOpID(repo)
	require.NoError(t, err)

	headOp, err = c.CurrentOpID(repo)
	require.NoError(t, err)
	st, err = c.CheckWorkingCopyStale(ws, "", headOp)
	require.NoError(t, err)
	assert.True(t, st.Stale)
	assert.NotEmpty(t, st.OperationID)
	assert.NotEqual(t, headOp, st.OperationID)

	opAfterStaleCheck, err := c.CurrentOpID(repo)
	require.NoError(t, err)
	assert.Equal(t, opBeforeStaleCheck, opAfterStaleCheck, "CheckWorkingCopyStale must not advance op log")

	// 4. After UpdateStale, workspace is fresh again.
	require.NoError(t, c.UpdateStale(ws))
	headOp, err = c.CurrentOpID(repo)
	require.NoError(t, err)
	st, err = c.CheckWorkingCopyStale(ws, "", headOp)
	require.NoError(t, err)
	assert.False(t, st.Stale)
}
