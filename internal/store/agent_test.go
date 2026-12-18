package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/proc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeProcs is a static process table for liveness tests.
type fakeProcs map[int]int64

func (f fakeProcs) Lookup(pid int) (proc.Info, error) {
	if start, ok := f[pid]; ok {
		return proc.Info{PID: pid, Start: start}, nil
	}
	return proc.Info{}, proc.ErrNotFound
}

func (f fakeProcs) Args(int) ([]string, error) { return nil, proc.ErrNotFound }

// deniedProcs fails every lookup without saying the process is gone, as a
// sandboxed sysctl or a hidepid /proc does.
type deniedProcs struct{}

func (deniedProcs) Lookup(int) (proc.Info, error) {
	return proc.Info{}, errors.New("operation not permitted")
}
func (deniedProcs) Args(int) ([]string, error) { return nil, errors.New("operation not permitted") }

var t0 = time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)

func policy(procs proc.Inspector) AgentPolicy {
	return AgentPolicy{Window: 10 * time.Minute, MaxAge: 24 * time.Hour, DaemonConversationMaxAge: time.Hour, Procs: procs}
}

func mustUpsert(t *testing.T, s *State, sess AgentSession, now time.Time) AgentSession {
	t.Helper()
	got, err := s.UpsertAgentSession(sess, now)
	require.NoError(t, err)
	return got
}

func TestUpsertAgentSessionMergesByID(t *testing.T) {
	s := NewState()
	first := mustUpsert(t, s, AgentSession{
		ID: "claude-aaaaaa", Tool: "claude", WorktreePath: "/ws", Branch: "main",
		ThemeID: "effort-x", PID: 10, ProcStart: 99, Source: SourceHook,
	}, t0)
	assert.Equal(t, t0, first.StartTime)
	assert.Equal(t, AgentUnknown, first.Status)

	later := t0.Add(time.Hour)
	second := mustUpsert(t, s, AgentSession{
		ID: "claude-aaaaaa", Tool: "claude", WorktreePath: "/ws", Status: AgentWaiting, Source: SourceInferred,
	}, later)
	assert.Equal(t, t0, second.StartTime, "StartTime is preserved")
	assert.Equal(t, later, second.LastActivity)
	assert.Equal(t, "main", second.Branch, "empty fields keep their stored value")
	assert.Equal(t, "effort-x", second.ThemeID)
	assert.Equal(t, 10, second.PID)
	assert.Equal(t, int64(99), second.ProcStart)
	assert.Equal(t, AgentWaiting, second.Status)
	assert.Equal(t, SourceHook, second.Source, "an inferred touch never downgrades a managed session")

	_, err := s.UpsertAgentSession(AgentSession{ID: "bad id", Tool: "x", WorktreePath: "/ws"}, t0)
	assert.Error(t, err)
	_, err = s.UpsertAgentSession(AgentSession{ID: "ok", WorktreePath: "/ws"}, t0)
	assert.Error(t, err, "a tool is required")
}

func TestAgentSessionCanWaitForMultiWorkspaceFocus(t *testing.T) {
	s := NewState()
	_, err := s.UpsertAgentSession(AgentSession{
		ID: "conv", Tool: "antigravity", MountedWorkspaces: []string{"/api"}, Source: SourceHook,
	}, t0)
	require.Error(t, err, "one mount still needs a workspace")

	initial := mustUpsert(t, s, AgentSession{
		ID: "conv", Tool: "antigravity", MountedWorkspaces: []string{"/api", "/web"}, Source: SourceHook,
	}, t0)
	assert.Empty(t, initial.WorktreePath)
	assert.Empty(t, initial.Branch)
	assert.Empty(t, AgentConflicts(s.ObserveAgentSessions(t0, policy(nil)))["conv"])

	focused := mustUpsert(t, s, AgentSession{
		ID: "conv", Tool: "antigravity", WorktreePath: "/web", RepoPath: "/mains/web", Branch: "feature", Source: SourceHook,
	}, t0.Add(time.Second))
	assert.Equal(t, []string{"/api", "/web"}, focused.MountedWorkspaces, "later events keep the mount list")

	assert.True(t, s.ClearAgentWorkspace("conv"))
	cleared := s.GetAgentSession("conv")
	require.NotNil(t, cleared)
	assert.Empty(t, cleared.WorktreePath)
	assert.Empty(t, cleared.RepoPath)
	assert.Empty(t, cleared.Branch)
	assert.Equal(t, []string{"/api", "/web"}, cleared.MountedWorkspaces)

	// Explicitly passing an empty non-nil mount list clears stored mounts once
	// the session has an active workspace.
	unmounted := mustUpsert(t, s, AgentSession{
		ID: "conv", Tool: "antigravity", WorktreePath: "/solo", MountedWorkspaces: []string{}, Source: SourceHook,
	}, t0.Add(2*time.Second))
	assert.Nil(t, unmounted.MountedWorkspaces)
}

// TestTwoSessionsOneWorkspace: two sessions share a workspace and are
// refreshed and removed independently.
func TestTwoSessionsOneWorkspace(t *testing.T) {
	s := NewState()
	mustUpsert(t, s, AgentSession{ID: "a", Tool: "claude", WorktreePath: "/ws"}, t0)
	mustUpsert(t, s, AgentSession{ID: "b", Tool: "claude", WorktreePath: "/ws"}, t0.Add(time.Minute))
	require.Len(t, s.AgentSessionsIn("/ws"), 2)
	assert.Equal(t, "b", s.AgentSessionsIn("/ws")[0].ID, "most recent first")

	mustUpsert(t, s, AgentSession{ID: "a", Tool: "claude", WorktreePath: "/ws", Status: AgentWaiting}, t0.Add(2*time.Minute))
	assert.Equal(t, AgentWaiting, s.GetAgentSession("a").Status)
	assert.Equal(t, AgentUnknown, s.GetAgentSession("b").Status, "b is untouched")

	assert.True(t, s.RemoveAgentSession("a"))
	assert.False(t, s.RemoveAgentSession("a"))
	require.Len(t, s.AgentSessionsIn("/ws"), 1)
	assert.Equal(t, "b", s.AgentSessionsIn("/ws")[0].ID)
}

// TestLivenessRules covers the liveness table with a fake clock well past the
// ten-minute window.
func TestLivenessRules(t *testing.T) {
	procs := fakeProcs{100: 5000, 200: 7777}
	p := policy(procs)
	now := t0.Add(30 * time.Minute)
	quiet := func(sess AgentSession) AgentSession {
		sess.LastActivity = t0
		sess.WorktreePath = "/ws"
		sess.Tool = "claude"
		return sess
	}

	cases := []struct {
		name string
		sess AgentSession
		want AgentLiveness
	}{
		{"recent activity is active", AgentSession{ID: "r", Source: SourceInferred, LastActivity: now.Add(-time.Minute)}, LivenessActive},
		{"verified live process stays (#61)", quiet(AgentSession{ID: "l", Source: SourceExplicit, PID: 100, ProcStart: 5000}), LivenessLive},
		{"reused PID is not live", quiet(AgentSession{ID: "x", Source: SourceExplicit, PID: 200, ProcStart: 5000}), LivenessGone},
		{"exited process is gone", quiet(AgentSession{ID: "d", Source: SourceHook, PID: 300, ProcStart: 1}), LivenessGone},
		{"no identity is uncertain", quiet(AgentSession{ID: "u", Source: SourceExplicit}), LivenessUncertain},
		{"hook without identity is uncertain", quiet(AgentSession{ID: "h", Source: SourceHook}), LivenessUncertain},
		{"inferred expires", quiet(AgentSession{ID: "i", Source: SourceInferred}), LivenessGone},
		{"inferred expires though its process runs", quiet(AgentSession{ID: "ip", Source: SourceInferred, PID: 100, ProcStart: 5000}), LivenessGone},
		{"a PID without a start token is no identity", quiet(AgentSession{ID: "p", Source: SourceExplicit, PID: 100}), LivenessUncertain},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.sess.Liveness(now, p))
		})
	}

	// A process that cannot be checked is not proof it exited: the session is
	// treated as having no identity (uncertain, then gone past the max age).
	for name, in := range map[string]proc.Inspector{"denied": deniedProcs{}, "no inspector": nil} {
		pd := policy(in)
		hook := quiet(AgentSession{ID: "v", Source: SourceHook, PID: 100, ProcStart: 5000})
		assert.Equal(t, LivenessUncertain, hook.Liveness(now, pd), name)
		assert.Equal(t, LivenessGone, hook.Liveness(t0.Add(48*time.Hour), pd), name+": past the max age")
		inferred := quiet(AgentSession{ID: "w", Source: SourceInferred, PID: 100, ProcStart: 5000})
		assert.Equal(t, LivenessGone, inferred.Liveness(now, pd), name+": inferred still expires")
	}

	// Past the maximum age an unverifiable session is gone, a live one is not.
	old := t0.Add(48 * time.Hour)
	assert.Equal(t, LivenessGone, quiet(AgentSession{ID: "u", Source: SourceExplicit}).Liveness(old, p))
	assert.Equal(t, LivenessLive, quiet(AgentSession{ID: "l", Source: SourceExplicit, PID: 100, ProcStart: 5000}).Liveness(old, p))

	conversation := quiet(AgentSession{ID: "agy", Tool: "antigravity", Source: SourceHook, Status: AgentWaiting, PID: 100, ProcStart: 5000})
	conversation.Tool = "antigravity"
	assert.Equal(t, LivenessActive, conversation.Liveness(t0.Add(5*time.Minute), p))
	assert.Equal(t, LivenessUncertain, conversation.Liveness(t0.Add(30*time.Minute), p), "a live app does not prove its conversation is open")
	assert.Equal(t, LivenessGone, conversation.Liveness(t0.Add(61*time.Minute), p))
	assert.Equal(t, LivenessGone, conversation.Liveness(t0.Add(time.Minute), policy(fakeProcs{})), "an exited app removes the conversation")

	conversation.Tool = "opencode"
	assert.Equal(t, LivenessActive, conversation.Liveness(t0.Add(5*time.Minute), p))
	assert.Equal(t, LivenessUncertain, conversation.Liveness(t0.Add(30*time.Minute), p), "a live daemon does not prove its conversation is open")
	assert.Equal(t, LivenessGone, conversation.Liveness(t0.Add(61*time.Minute), p))
	assert.Equal(t, LivenessGone, conversation.Liveness(t0.Add(time.Minute), policy(fakeProcs{})), "an exited daemon removes the conversation immediately")
	conversation.Source = SourceExplicit
	assert.Equal(t, LivenessLive, conversation.Liveness(t0.Add(61*time.Minute), p), "explicit sessions keep process liveness")
}

// TestPruneAgentSessionsFollowsLiveness: pruning removes exactly the gone
// sessions and keeps live and uncertain ones, matching what is listed.
func TestPruneAgentSessionsFollowsLiveness(t *testing.T) {
	s := NewState()
	add := func(sess AgentSession) {
		sess.Tool, sess.WorktreePath, sess.LastActivity = "claude", "/ws", t0
		s.AgentSessions[sess.ID] = sess
	}
	add(AgentSession{ID: "live", Source: SourceExplicit, PID: 100, ProcStart: 5000})
	add(AgentSession{ID: "reused", Source: SourceExplicit, PID: 200, ProcStart: 5000})
	add(AgentSession{ID: "uncertain", Source: SourceHook})
	add(AgentSession{ID: "inferred", Source: SourceInferred})

	p := policy(fakeProcs{100: 5000, 200: 1})
	now := t0.Add(11 * time.Minute)
	assert.Equal(t, 2, s.PruneAgentSessions(now, p))
	assert.NotNil(t, s.GetAgentSession("live"))
	assert.NotNil(t, s.GetAgentSession("uncertain"))
	assert.Nil(t, s.GetAgentSession("reused"))
	assert.Nil(t, s.GetAgentSession("inferred"))

	var ids []string
	for _, o := range s.ObserveAgentSessions(now, p) {
		ids = append(ids, o.ID)
	}
	assert.ElementsMatch(t, []string{"live", "uncertain"}, ids)
}

// TestAgentConflictsAcrossWorkspaces: two active sessions on the same
// repository and bookmark conflict even from different workspaces; a different
// bookmark, a missing bookmark or an uncertain session does not.
func TestAgentConflictsAcrossWorkspaces(t *testing.T) {
	obs := []ObservedSession{
		{AgentSession: AgentSession{ID: "a", WorktreePath: "/repo", RepoPath: "/repo", Branch: "feat"}, Liveness: LivenessActive},
		{AgentSession: AgentSession{ID: "b", WorktreePath: "/wt/feat", RepoPath: "/repo", Branch: "feat"}, Liveness: LivenessLive},
		{AgentSession: AgentSession{ID: "c", WorktreePath: "/wt/other", RepoPath: "/repo", Branch: "other"}, Liveness: LivenessActive},
		{AgentSession: AgentSession{ID: "d", WorktreePath: "/wt/nob", RepoPath: "/repo"}, Liveness: LivenessActive},
		{AgentSession: AgentSession{ID: "e", WorktreePath: "/wt/x", RepoPath: "/repo", Branch: "feat"}, Liveness: LivenessUncertain},
	}
	got := AgentConflicts(obs)
	assert.Equal(t, []string{"b"}, got["a"])
	assert.Equal(t, []string{"a"}, got["b"])
	assert.NotContains(t, got, "c")
	assert.NotContains(t, got, "d")
	assert.NotContains(t, got, "e")
}

func TestNewAgentSessionID(t *testing.T) {
	id := NewAgentSessionID("Claude")
	assert.Regexp(t, `^claude-[0-9a-f]{6}$`, id)
	assert.NotEqual(t, id, NewAgentSessionID("claude"))
	assert.Regexp(t, `^agent-[0-9a-f]{6}$`, NewAgentSessionID(""))
	assert.True(t, ValidAgentSessionID("3f0e8c7a-1b2c-4d5e-8f90-123456789abc"))
	assert.False(t, ValidAgentSessionID("a;rm -rf"))
	assert.False(t, ValidAgentSessionID(""))
}

// TestNormalizeRepairsOldBinaryWrites: an entry written into v3 state by an
// older binary (workspace-keyed, no ID) is rekeyed rather than colliding.
func TestNormalizeRepairsOldBinaryWrites(t *testing.T) {
	in := map[string]AgentSession{
		"claude-abc123": {ID: "claude-abc123", Tool: "claude", WorktreePath: "/ws", Source: SourceHook},
		"/ws":           {Tool: "claude", WorktreePath: "/ws", PID: 77},
	}
	out := normalizeAgentSessions(in)
	require.Len(t, out, 2)
	assert.Equal(t, SourceHook, out["claude-abc123"].Source)
	legacy := out[legacyAgentSessionID("claude", "/ws")]
	assert.Equal(t, "/ws", legacy.WorktreePath)
	assert.Zero(t, legacy.PID)
}

// TestUpsertEnforcesInvariants: tool names are normalized, and a PID without
// a start token is dropped rather than stored as a half identity.
func TestUpsertEnforcesInvariants(t *testing.T) {
	s := NewState()
	got := mustUpsert(t, s, AgentSession{ID: "a", Tool: " Claude ", WorktreePath: "/ws", PID: 42}, t0)
	assert.Equal(t, "claude", got.Tool)
	assert.Zero(t, got.PID)
	assert.False(t, got.HasProcess())
}

// TestSetAgentBookmarkClears: the merge keeps a bookmark when given "", so
// clearing goes through SetAgentBookmark.
func TestSetAgentBookmarkClears(t *testing.T) {
	s := NewState()
	mustUpsert(t, s, AgentSession{ID: "a", Tool: "claude", WorktreePath: "/ws", Branch: "feat"}, t0)
	assert.Equal(t, "feat", mustUpsert(t, s, AgentSession{ID: "a", Tool: "claude", WorktreePath: "/ws"}, t0).Branch)
	require.True(t, s.SetAgentBookmark("a", ""))
	assert.Empty(t, s.GetAgentSession("a").Branch)
	assert.False(t, s.SetAgentBookmark("missing", "x"))
}

// TestClearAgentProcess: the merge keeps a process identity when given none,
// so clearing goes through ClearAgentProcess.
func TestClearAgentProcess(t *testing.T) {
	s := NewState()
	mustUpsert(t, s, AgentSession{ID: "a", Tool: "claude", WorktreePath: "/ws", PID: 200, ProcStart: 42}, t0)
	assert.True(t, mustUpsert(t, s, AgentSession{ID: "a", Tool: "claude", WorktreePath: "/ws"}, t0).HasProcess())
	require.True(t, s.ClearAgentProcess("a"))
	sess := s.GetAgentSession("a")
	assert.Zero(t, sess.PID)
	assert.Zero(t, sess.ProcStart)
	assert.False(t, s.ClearAgentProcess("missing"))
}

func TestParseAgentStatusRejectsUnknown(t *testing.T) {
	st, err := ParseAgentStatus(" Waiting ")
	require.NoError(t, err)
	assert.Equal(t, AgentWaiting, st)
	_, err = ParseAgentStatus("unknown")
	assert.Error(t, err, "unknown is recorded by wgo, not reported by users")
}

// TestNormalizeRepairsStrippedV3Entry: a pre-v3 binary that rewrote v3 state
// drops id, source, status and proc_start but keeps the map key. The hook's
// session ID survives as the key, so the next hook event finds the session.
func TestNormalizeRepairsStrippedV3Entry(t *testing.T) {
	const uuid = "3f0e8c7a-1b2c-4d5e-8f90-123456789abc"
	out := normalizeAgentSessions(map[string]AgentSession{
		uuid: {Tool: "claude", WorktreePath: "/ws", PID: 200},
	})
	sess, ok := out[uuid]
	require.True(t, ok)
	assert.Equal(t, uuid, sess.ID)
	assert.Equal(t, SourceExplicit, sess.Source)
	assert.Equal(t, AgentUnknown, sess.Status)
	assert.Zero(t, sess.PID, "a PID without its start token cannot be verified")
}

// TestNormalizeCollisionSuffixKeepsIDValid: renaming a colliding ID never
// produces one ValidAgentSessionID rejects.
func TestNormalizeCollisionSuffixKeepsIDValid(t *testing.T) {
	long := strings.Repeat("a", 128)
	out := normalizeAgentSessions(map[string]AgentSession{
		"k1": {ID: long, Tool: "claude", WorktreePath: "/ws"},
		"k2": {ID: long, Tool: "claude", WorktreePath: "/ws2"},
	})
	require.Len(t, out, 2)
	for id := range out {
		assert.True(t, ValidAgentSessionID(id), id)
	}
}
