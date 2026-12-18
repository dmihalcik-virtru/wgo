//go:build unix

package cmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// realLookupWorkspace is lookupWorkspace before any test stubs it.
var realLookupWorkspace = lookupWorkspace

// TestLookupWorkspaceTimesOut: a jj that never answers (stuck on a huge or
// wedged repo, say) costs lookupWorkspace workspaceLookupTimeout, not
// the hook's whole budget, and jj is run without snapshotting.
func TestLookupWorkspaceTimesOut(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	require.NoError(t, err)
	bin, ws := t.TempDir(), t.TempDir()
	argsFile := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\necho \"$@\" >> " + argsFile + "\nexec " + sleep + " 30\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "jj"), []byte(script), 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(ws, ".jj"), 0o755))
	t.Setenv("PATH", bin)
	old := workspaceLookupTimeout
	workspaceLookupTimeout = time.Second
	t.Cleanup(func() { workspaceLookupTimeout = old })

	start := time.Now()
	_, err = realLookupWorkspace(ws)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 5*time.Second, "jj is interrupted, not waited for")

	args, err := os.ReadFile(argsFile)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(args), "--ignore-working-copy "), "jj ran as %q", args)
}

// TestAgentHookReportsJJTimeout: a new session whose workspace jj could not
// resolve in time is not recorded, and the warning says jj was slow rather
// than blaming Claude Code's PATH.
func TestAgentHookReportsJJTimeout(t *testing.T) {
	e := newAgentEnv(t)
	lookupWorkspace = func(string) (workspaceInfo, error) {
		return workspaceInfo{}, context.DeadlineExceeded
	}
	runHookFixture(t, "post_tool_use.json", "PostToolUse")
	assert.Nil(t, loadState(t).GetAgentSession(hookSessionID))
	msg := hookWarning(t, e.warnings.String())
	assert.Contains(t, msg, "did not resolve the workspace at /ws/sub/dir")
	assert.NotContains(t, msg, "PATH")
}

// holdStateLock takes state.json's lock the way another wgo would and returns
// a function that releases it. flock locks belong to an open file
// description, so this contends with the hook in the same process.
func holdStateLock(t *testing.T) (release func()) {
	t.Helper()
	s, err := store.New()
	require.NoError(t, err)
	require.NoError(t, s.EnsureDir())
	f, err := os.OpenFile(s.LockPath(), os.O_CREATE|os.O_RDWR, 0o644)
	require.NoError(t, err)
	t.Cleanup(func() { f.Close() })
	require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX))
	return func() { assert.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_UN)) }
}

// TestAgentHookGivesUpOnHeldStateLock: while another wgo holds state.json's
// lock, a hook gives up after hookLockTimeout instead of holding up the
// prompt until Claude Code kills it, warns with a way to find the holder,
// and records the session on a later event once the lock is free.
func TestAgentHookGivesUpOnHeldStateLock(t *testing.T) {
	e := newAgentEnv(t)
	old := hookLockTimeout
	hookLockTimeout = 50 * time.Millisecond
	t.Cleanup(func() { hookLockTimeout = old })
	release := holdStateLock(t)

	start := time.Now()
	runHookFixture(t, "post_tool_use.json", "UserPromptSubmit")
	assert.Less(t, time.Since(start), 2*time.Second)
	assert.Nil(t, loadState(t).GetAgentSession(hookSessionID))
	msg := hookWarning(t, e.warnings.String())
	assert.Contains(t, msg, "still held after")
	assert.Contains(t, msg, "the next event retries")
	assert.Contains(t, msg, "lsof ")

	release()
	e.advance(time.Second)
	runHookFixture(t, "post_tool_use.json", "PostToolUse")
	assert.NotNil(t, loadState(t).GetAgentSession(hookSessionID))
}

// TestAgentHookSessionEndWaitsLongerForStateLock: SessionEnd is never
// retried, so it waits hookRemoveLockTimeout rather than hookLockTimeout for
// a held lock; a lock held past even that leaves the session in place.
func TestAgentHookSessionEndWaitsLongerForStateLock(t *testing.T) {
	e := newAgentEnv(t)
	runHookFixture(t, "post_tool_use.json", "PostToolUse")
	require.NotNil(t, loadState(t).GetAgentSession(hookSessionID))
	oldLock, oldRemove := hookLockTimeout, hookRemoveLockTimeout
	hookLockTimeout, hookRemoveLockTimeout = time.Millisecond, 5*time.Second
	t.Cleanup(func() { hookLockTimeout, hookRemoveLockTimeout = oldLock, oldRemove })

	release := holdStateLock(t)
	released := make(chan struct{})
	time.AfterFunc(100*time.Millisecond, func() { release(); close(released) })
	runHookFixture(t, "session_end.json", "SessionEnd")
	<-released
	assert.Nil(t, loadState(t).GetAgentSession(hookSessionID), "removed once the lock came free")

	runHookFixture(t, "post_tool_use.json", "PostToolUse")
	require.NotNil(t, loadState(t).GetAgentSession(hookSessionID))
	hookRemoveLockTimeout = 50 * time.Millisecond
	release = holdStateLock(t)
	runHookFixture(t, "session_end.json", "SessionEnd")
	release()
	assert.NotNil(t, loadState(t).GetAgentSession(hookSessionID))
	assert.Empty(t, e.warnings.String(), "Claude Code discards SessionEnd's systemMessage")
}

// Codex only permits a three-second SessionEnd hook. A contended state lock
// must release the hook before Codex kills it.
func TestAgentHookCodexSessionEndFitsTimeout(t *testing.T) {
	newAgentEnv(t)
	const payload = `{"session_id":"thr_123","cwd":"/ws","hook_event_name":"SessionStart"}`
	require.NoError(t, runAgentHook(strings.NewReader(payload), "", "codex"))
	require.NotNil(t, loadState(t).GetAgentSession("thr_123"))

	release := holdStateLock(t)
	start := time.Now()
	end := `{"session_id":"thr_123","cwd":"/ws","hook_event_name":"SessionEnd"}`
	require.NoError(t, runAgentHook(strings.NewReader(end), "", "codex"))
	assert.Less(t, time.Since(start), 3*time.Second)
	release()
	assert.NotNil(t, loadState(t).GetAgentSession("thr_123"), "timed-out removal leaves the session for pruning")
}
