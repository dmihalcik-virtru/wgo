package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/jjtest"
	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// findingsText flattens findings for substring assertions; the exact wording is
// not the contract, the named path and suggested command are.
func findingsText(findings []doctorFinding) string {
	var sb strings.Builder
	for _, f := range findings {
		sb.WriteString(f.Repo)
		sb.WriteString(" ")
		sb.WriteString(f.Issue)
		sb.WriteString("\n")
	}
	return sb.String()
}

func TestCheckMainWorkspaceCleanClone(t *testing.T) {
	f := newMainsFixture(t)

	if got := checkMainWorkspace(f.JJ, f.Cfg, f.RepoPath); len(got) != 0 {
		t.Errorf("checkMainWorkspace on a clean clone = %v, want no findings", got)
	}
}

func TestCheckMainWorkspaceReportsStrandedWork(t *testing.T) {
	f := newMainsFixture(t)
	mustJJ(t, f.RepoPath, "describe", "-m", "wip: stranded")
	if err := os.WriteFile(filepath.Join(f.RepoPath, "s.txt"), []byte("s\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	got := findingsText(checkMainWorkspace(f.JJ, f.Cfg, f.RepoPath))
	if !strings.Contains(got, "wgo park") {
		t.Errorf("finding should suggest `wgo park`, got:\n%s", got)
	}
	wantDest := filepath.Join(f.WorktreesDir, "wip-stranded", testRepo)
	if !strings.Contains(got, wantDest) {
		t.Errorf("finding should name the destination %s, got:\n%s", wantDest, got)
	}
}

func TestCheckMainWorkspaceReportsRedundantTrunkWorkspace(t *testing.T) {
	f := newMainsFixture(t)
	junk := filepath.Join(f.WorktreesDir, "main", testRepo)
	if err := os.MkdirAll(filepath.Dir(junk), 0o755); err != nil {
		t.Fatalf("mkdir junk parent: %v", err)
	}
	mustJJ(t, f.RepoPath, "workspace", "add", "--name", "main", junk)

	got := findingsText(checkMainWorkspace(f.JJ, f.Cfg, f.RepoPath))
	if !strings.Contains(got, junk) {
		t.Errorf("finding should name the redundant workspace %s, got:\n%s", junk, got)
	}
}

// TestCheckMainWorkspaceSkipsSecondaryWorkspaces keeps doctor from reporting a
// feature workspace's own in-progress work as "stranded" — that work is exactly
// where it belongs.
func TestCheckMainWorkspaceSkipsSecondaryWorkspaces(t *testing.T) {
	f := newMainsFixture(t)
	ws := jjtest.NewWorkspace(t, f.RepoPath, "feature")
	mustJJ(t, ws, "describe", "-m", "wip: legitimate feature work")

	if got := checkMainWorkspace(f.JJ, f.Cfg, ws); len(got) != 0 {
		t.Errorf("checkMainWorkspace on a secondary workspace = %v, want no findings", got)
	}
}

func TestDoctorDeduplicatesMultipleWorktreesAndChecksDiscoveredMains(t *testing.T) {
	f := newMainsFixture(t)
	f.Cfg.Doctor.SpecRequired = true
	f.Cfg.Doctor.ExcludeBookmarks = []string{"main"}

	// Create two secondary worktrees on separate bookmarks without specs.
	ws1 := filepath.Join(f.WorktreesDir, "feat-1", testRepo)
	ws2 := filepath.Join(f.WorktreesDir, "feat-2", testRepo)
	require.NoError(t, os.MkdirAll(filepath.Dir(ws1), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(ws2), 0o755))
	mustJJ(t, f.RepoPath, "workspace", "add", "--name", "feat-1", ws1)
	mustJJ(t, f.RepoPath, "workspace", "add", "--name", "feat-2", ws2)
	mustJJ(t, ws1, "bookmark", "create", "feat-1", "-r", "@")
	mustJJ(t, ws2, "bookmark", "create", "feat-2", "-r", "@")

	// Strand work on the main clone's @ (which is NOT in state.Repos).
	mustJJ(t, f.RepoPath, "describe", "-m", "wip: stranded")
	require.NoError(t, os.WriteFile(filepath.Join(f.RepoPath, "s.txt"), []byte("s\n"), 0o644))

	// Seed state.Repos with both secondary worktrees, NOT the main clone.
	state := store.NewState()
	state.AddRepo(ws1, "")
	state.AddRepo(ws2, "")

	findings := collectDoctorFindings(f.JJ, state, f.Cfg)

	var strandedCount, feat1SpecCount, feat2SpecCount, migrateCount int
	for _, fd := range findings {
		switch {
		case strings.Contains(fd.Issue, "work stranded on @"):
			strandedCount++
		case fd.Bookmark == "feat-1" && strings.Contains(fd.Issue, "spec_required"):
			feat1SpecCount++
		case fd.Bookmark == "feat-2" && strings.Contains(fd.Issue, "spec_required"):
			feat2SpecCount++
		case strings.Contains(fd.Issue, "secondary workspace tracked in state.json"):
			migrateCount++
		}
	}

	assert.Equal(t, 1, strandedCount, "discovered main clone should be checked once for stranded work")
	assert.Equal(t, 1, feat1SpecCount, "feat-1 should not produce duplicate findings across multiple tracked worktrees")
	assert.Equal(t, 1, feat2SpecCount, "feat-2 should not produce duplicate findings across multiple tracked worktrees")
	assert.Equal(t, 2, migrateCount, "each secondary worktree in state.Repos should suggest wgo doctor --fix")
}

func TestDoctorDiscoveredMainCloneCheckedWithEmptyState(t *testing.T) {
	f := newMainsFixture(t)
	mustJJ(t, f.RepoPath, "describe", "-m", "wip: stranded")
	require.NoError(t, os.WriteFile(filepath.Join(f.RepoPath, "s.txt"), []byte("s\n"), 0o644))

	findings := collectDoctorFindings(f.JJ, store.NewState(), f.Cfg)
	assert.Contains(t, findingsText(findings), "wgo park")
}

func TestDoctorCheckBookmarkSupportsCanonicalAndLegacyAnnotations(t *testing.T) {
	f := newMainsFixture(t)
	ws := jjtest.NewWorkspace(t, f.RepoPath, "gh-157")
	specFile := filepath.Join(ws, "spec", "gh-157.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(specFile), 0o755))
	require.NoError(t, os.WriteFile(specFile, []byte("# spec\n"), 0o644))

	docCfg := &config.DoctorConfig{SpecRequired: true}
	wsInfo := jj.Workspace{Name: "gh-157", Path: ws}

	// Canonical main-clone key finds spec in secondary workspace.
	canonicalState := store.NewState()
	canonicalState.SetSpec(f.RepoPath, "gh-157-fix", "spec/gh-157.md", "draft")
	assert.Empty(t, checkBookmark(canonicalState, docCfg, f.RepoPath, wsInfo, "gh-157-fix"))

	// Legacy worktree-path key is still honored via LookupAnnotation.
	legacyState := store.NewState()
	legacyState.SetSpec(ws, "gh-157-fix", "spec/gh-157.md", "draft")
	assert.Empty(t, checkBookmark(legacyState, docCfg, f.RepoPath, wsInfo, "gh-157-fix"))
}

func TestFixDoctorStatePrunesDeletedAndMigratesSecondaryWithoutTouchingRepos(t *testing.T) {
	f := newMainsFixture(t)
	require.NoError(t, os.MkdirAll(f.WorktreesDir, 0o755))

	liveWS := filepath.Join(f.WorktreesDir, "live-feat", testRepo)
	require.NoError(t, os.MkdirAll(filepath.Dir(liveWS), 0o755))
	mustJJ(t, f.RepoPath, "workspace", "add", "--name", "live-feat", liveWS)

	deletedWS := filepath.Join(f.WorktreesDir, "deleted-feat", testRepo)
	notRepo := filepath.Join(t.TempDir(), "plain-dir")
	require.NoError(t, os.MkdirAll(notRepo, 0o755))

	st := store.NewWithDir(t.TempDir())
	require.NoError(t, st.MutateState(func(s *store.State) (bool, error) {
		s.AddRepo(liveWS, "")
		s.AddAnnotation(liveWS, "live-feat", "live work purpose")
		s.AddRepo(deletedWS, "")
		s.AddAnnotation(deletedWS, "deleted-feat", "gone purpose")
		s.AddRepo(notRepo, "")
		return true, nil
	}))

	// Even with an unsnapshotted file in the main clone, doctor --fix must not
	// snapshot or otherwise modify any repository on disk.
	require.NoError(t, os.WriteFile(filepath.Join(f.RepoPath, "unsnapshotted.txt"), []byte("x\n"), 0o644))
	opBefore := strings.TrimSpace(mustJJ(t, f.RepoPath, "op", "log", "--ignore-working-copy", "--no-graph", "-n", "1", "-T", "id"))

	var buf bytes.Buffer
	pruned, migrated, err := fixDoctorState(f.JJ, st, f.Cfg, &buf)
	require.NoError(t, err)
	require.Len(t, pruned, 1)
	assert.Equal(t, deletedWS, pruned[0].Path)
	require.Len(t, migrated, 1)
	assert.Equal(t, liveWS, migrated[0].Path)
	assert.Equal(t, canonicalPath(f.RepoPath), canonicalPath(migrated[0].MainRoot))

	// Verify state.json was updated cleanly.
	updated, err := st.LoadState()
	require.NoError(t, err)
	assert.Nil(t, updated.GetRepo(deletedWS))
	assert.Nil(t, updated.GetAnnotation(deletedWS, "deleted-feat"))
	assert.Nil(t, updated.GetRepo(liveWS))
	assert.Nil(t, updated.GetAnnotation(liveWS, "live-feat"))

	mainRepo := updated.GetRepo(migrated[0].MainRoot)
	require.NotNil(t, mainRepo)
	assert.NotEmpty(t, mainRepo.RemoteURL, "migrated main repo should carry origin remote URL")
	ann := updated.GetAnnotation(migrated[0].MainRoot, "live-feat")
	require.NotNil(t, ann)
	assert.Equal(t, "live work purpose", ann.Purpose)

	// Existing non-jj directory is NOT deleted from state by --fix.
	assert.NotNil(t, updated.GetRepo(notRepo))

	// Repository on disk was never modified.
	opAfter := strings.TrimSpace(mustJJ(t, f.RepoPath, "op", "log", "--ignore-working-copy", "--no-graph", "-n", "1", "-T", "id"))
	assert.Equal(t, opBefore, opAfter, "doctor --fix must never modify any repository on disk")

	// Second run is a no-op.
	pruned2, migrated2, err := fixDoctorState(f.JJ, st, f.Cfg, &buf)
	require.NoError(t, err)
	assert.Empty(t, pruned2)
	assert.Empty(t, migrated2)
}

func TestPlanStateReposGuardsUnmountedRoots(t *testing.T) {
	jjc := jj.NewCLI()

	t.Run("missing worktrees_dir guards entries beneath it", func(t *testing.T) {
		tmp := t.TempDir()
		unmountedWT := filepath.Join(tmp, "external-volume", "worktrees")
		entry := filepath.Join(unmountedWT, "feat-1", "repo")

		cfg := &config.Config{
			Worktree: config.WorktreeConfig{WorktreesDir: unmountedWT},
		}
		st := store.NewWithDir(t.TempDir())
		require.NoError(t, st.MutateState(func(s *store.State) (bool, error) {
			s.AddRepo(entry, "")
			return true, nil
		}))

		state, err := st.LoadState()
		require.NoError(t, err)
		plan := planStateRepos(cfg, jjc, state)
		require.Len(t, plan.Entries, 1)
		assert.Equal(t, StateActionUnmounted, plan.Entries[0].Kind)
		assert.Equal(t, unmountedWT, plan.Entries[0].Root)
		assert.False(t, plan.HasFixes())

		pruned, migrated, err := fixDoctorState(jjc, st, cfg, nil)
		require.NoError(t, err)
		assert.Empty(t, pruned)
		assert.Empty(t, migrated)

		reloaded, err := st.LoadState()
		require.NoError(t, err)
		assert.NotNil(t, reloaded.GetRepo(entry), "entry under unmounted root must never be pruned")
	})

	t.Run("most-specific missing root guards even when parent base_dir mountpoint exists", func(t *testing.T) {
		mountPoint := filepath.Join(t.TempDir(), "mnt-ext")
		require.NoError(t, os.MkdirAll(mountPoint, 0o755)) // empty mountpoint dir exists
		unmountedWT := filepath.Join(mountPoint, "worktrees")
		entry := filepath.Join(unmountedWT, "feat-2", "repo")

		cfg := &config.Config{
			Discovery: config.DiscoveryConfig{BaseDirs: []string{mountPoint}},
			Worktree:  config.WorktreeConfig{WorktreesDir: unmountedWT},
		}
		state := store.NewState()
		state.AddRepo(entry, "")

		plan := planStateRepos(cfg, jjc, state)
		require.Len(t, plan.Entries, 1)
		assert.Equal(t, StateActionUnmounted, plan.Entries[0].Kind)
		assert.Equal(t, unmountedWT, plan.Entries[0].Root)
	})

	t.Run("missing discovery base_dir guards entries beneath it", func(t *testing.T) {
		unmountedBase := filepath.Join(t.TempDir(), "offline-drive", "repos")
		entry := filepath.Join(unmountedBase, "org", "repo")

		cfg := &config.Config{
			Discovery: config.DiscoveryConfig{BaseDirs: []string{unmountedBase}},
		}
		state := store.NewState()
		state.AddRepo(entry, "")

		plan := planStateRepos(cfg, jjc, state)
		require.Len(t, plan.Entries, 1)
		assert.Equal(t, StateActionUnmounted, plan.Entries[0].Kind)
		assert.Equal(t, unmountedBase, plan.Entries[0].Root)
	})

	t.Run("mounted empty worktrees_dir allows pruning deleted worktree", func(t *testing.T) {
		wtDir := filepath.Join(t.TempDir(), "worktrees")
		require.NoError(t, os.MkdirAll(wtDir, 0o755))
		entry := filepath.Join(wtDir, "gh-157", "repo")

		cfg := &config.Config{
			Worktree: config.WorktreeConfig{WorktreesDir: wtDir},
		}
		state := store.NewState()
		state.AddRepo(entry, "")

		plan := planStateRepos(cfg, jjc, state)
		require.Len(t, plan.Entries, 1)
		assert.Equal(t, StateActionPrune, plan.Entries[0].Kind)
	})

	t.Run("outside configured roots requires existing parent directory", func(t *testing.T) {
		existingParent := t.TempDir()
		deletedWithParent := filepath.Join(existingParent, "deleted-repo")
		deletedWithoutParent := filepath.Join(existingParent, "unmounted-vol", "sub", "repo")

		cfg := &config.Config{}
		state := store.NewState()
		state.AddRepo(deletedWithParent, "")
		state.AddRepo(deletedWithoutParent, "")

		plan := planStateRepos(cfg, jjc, state)
		byPath := map[string]StateRepoActionKind{}
		for _, e := range plan.Entries {
			byPath[e.Path] = e.Kind
		}
		assert.Equal(t, StateActionPrune, byPath[deletedWithParent])
		assert.Equal(t, StateActionUnmounted, byPath[deletedWithoutParent])
	})
}

func TestDoctorCheckRepoHandlesStaleAndOrphanWorkspaces(t *testing.T) {
	f := newMainsFixture(t)
	f.Cfg.Doctor.SpecRequired = true
	f.Cfg.Doctor.ExcludeBookmarks = []string{"main"}

	// Create a secondary workspace with a committed file and bookmark on @,
	// then abandon its parent from the main repo so its working copy becomes stale.
	staleWS := filepath.Join(f.WorktreesDir, "stale-ws", testRepo)
	require.NoError(t, os.MkdirAll(filepath.Dir(staleWS), 0o755))
	mustJJ(t, f.RepoPath, "workspace", "add", "--name", "stale-ws", staleWS)
	jjtest.Commit(t, staleWS, "feature", map[string]string{"f.txt": "f\n"})
	mustJJ(t, staleWS, "bookmark", "create", "stale-feat", "-r", "@")
	mustJJ(t, f.RepoPath, "abandon", "stale-ws@-")

	// Confirm the workspace really is stale when read without --ignore-working-copy.
	_, staleErr := f.JJ.CurrentChange(staleWS)
	require.Error(t, staleErr)
	require.Contains(t, staleErr.Error(), "working copy is stale")

	// Also create an orphaned workspace (directory deleted on disk).
	orphanWS := filepath.Join(f.WorktreesDir, "orphan-ws", testRepo)
	require.NoError(t, os.MkdirAll(filepath.Dir(orphanWS), 0o755))
	mustJJ(t, f.RepoPath, "workspace", "add", "--name", "orphan-ws", orphanWS)
	require.NoError(t, os.RemoveAll(orphanWS))

	opBefore, err := f.JJ.CurrentOpID(f.RepoPath)
	require.NoError(t, err)

	findings := checkRepo(f.JJ, store.NewState(), f.Cfg, f.RepoPath)
	text := findingsText(findings)

	// Stale workspace is reported concisely with remediation hints (no raw -T template dump).
	assert.Contains(t, text, "working copy is stale")
	assert.Contains(t, text, "wgo doctor --fix")
	assert.Contains(t, text, "workspace update-stale")
	assert.NotContains(t, text, "escape_json", "raw jj -T templates must never be dumped")

	// Bookmark/spec rules are still evaluated on the stale workspace.
	assert.Contains(t, text, "spec_required: no spec recorded for this bookmark")

	// Orphaned workspace is reported with wgo clean hint.
	assert.Contains(t, text, "orphaned workspace")
	assert.Contains(t, text, "wgo clean --worktrees")

	// Read-only check never advances the operation log.
	opAfter, err := f.JJ.CurrentOpID(f.RepoPath)
	require.NoError(t, err)
	assert.Equal(t, opBefore, opAfter)
}

func TestDoctorReadOnlyNeverSnapshotsDirtyWorkspaces(t *testing.T) {
	f := newMainsFixture(t)
	ws := filepath.Join(f.WorktreesDir, "dirty-ws", testRepo)
	require.NoError(t, os.MkdirAll(filepath.Dir(ws), 0o755))
	mustJJ(t, f.RepoPath, "workspace", "add", "--name", "dirty-ws", ws)

	// Write unsnapshotted files in both main clone and secondary workspace.
	require.NoError(t, os.WriteFile(filepath.Join(f.RepoPath, "dirty-main.txt"), []byte("main\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws, "dirty-ws.txt"), []byte("ws\n"), 0o644))

	opBefore, err := f.JJ.CurrentOpID(f.RepoPath)
	require.NoError(t, err)

	_ = collectDoctorFindings(f.JJ, store.NewState(), f.Cfg)

	opAfter, err := f.JJ.CurrentOpID(f.RepoPath)
	require.NoError(t, err)
	assert.Equal(t, opBefore, opAfter, "plain wgo doctor must never snapshot dirty main or secondary working copies")
}

// makeStaleWorkspace creates a secondary workspace under f.WorktreesDir whose
// working copy is stale relative to f.RepoPath.
func makeStaleWorkspace(t *testing.T, f *mainsFixture, name string) string {
	t.Helper()
	ws := filepath.Join(f.WorktreesDir, name, testRepo)
	require.NoError(t, os.MkdirAll(filepath.Dir(ws), 0o755))
	mustJJ(t, f.RepoPath, "workspace", "add", "--name", name, ws)
	jjtest.Commit(t, ws, "work "+name, map[string]string{name + ".txt": name + "\n"})
	mustJJ(t, f.RepoPath, "abandon", name+"@-")
	return ws
}

func TestRunDoctorFixDryRunListsRemediationsWithoutMutating(t *testing.T) {
	f := newMainsFixture(t)
	require.NoError(t, os.MkdirAll(f.WorktreesDir, 0o755))

	freeWS := makeStaleWorkspace(t, f, "free-stale")
	agentWS := makeStaleWorkspace(t, f, "agent-stale")
	deletedWS := filepath.Join(f.WorktreesDir, "deleted-ws", testRepo)

	now := time.Now()
	st := store.NewWithDir(t.TempDir())
	require.NoError(t, st.MutateState(func(s *store.State) (bool, error) {
		s.AddRepo(deletedWS, "")
		s.AgentSessions["sess-live"] = store.AgentSession{
			ID:           "sess-live",
			Tool:         "opencode",
			Source:       store.SourceHook,
			WorktreePath: agentWS,
			LastActivity: now.Add(-1 * time.Minute),
		}
		return true, nil
	}))

	opBefore, err := f.JJ.CurrentOpID(f.RepoPath)
	require.NoError(t, err)

	var buf bytes.Buffer
	res, err := runDoctorFix(f.JJ, st, f.Cfg, doctorFixOpts{
		DryRun:      true,
		Now:         func() time.Time { return now },
		AgentPolicy: store.AgentPolicy{Window: 10 * time.Minute, MaxAge: 24 * time.Hour},
		Out:         &buf,
	})
	require.NoError(t, err)

	require.Len(t, res.PrunedState, 1)
	require.Len(t, res.StaleOutcomes, 2)
	out := buf.String()
	assert.Contains(t, out, "would prune stale state.json entry "+deletedWS)
	assert.Contains(t, out, "would update stale workspace "+canonicalPath(freeWS))
	assert.Contains(t, out, "would skip stale workspace "+canonicalPath(agentWS))
	assert.Contains(t, out, "live opencode session sess-live")

	// Neither state.json nor jj operation log was modified.
	reloaded, err := st.LoadState()
	require.NoError(t, err)
	assert.NotNil(t, reloaded.GetRepo(deletedWS), "--dry-run must not mutate state.json")

	opAfter, err := f.JJ.CurrentOpID(f.RepoPath)
	require.NoError(t, err)
	assert.Equal(t, opBefore, opAfter, "--dry-run must not mutate jj operation log")

	stFree, err := f.JJ.CheckWorkingCopyStale(freeWS, "", opAfter)
	require.NoError(t, err)
	assert.True(t, stFree.Stale, "--dry-run must leave stale workspace untouched")
}

func TestRunDoctorFixUpdatesStaleSkipsLiveAgentAndReportsDivergentEdits(t *testing.T) {
	f := newMainsFixture(t)
	require.NoError(t, os.MkdirAll(f.WorktreesDir, 0o755))

	cleanWS := makeStaleWorkspace(t, f, "clean-stale")
	agentWS := makeStaleWorkspace(t, f, "agent-stale")
	expiredAgentWS := makeStaleWorkspace(t, f, "expired-agent-stale")
	dirtyWS := makeStaleWorkspace(t, f, "dirty-stale")

	// Write an unsnapshotted edit in dirtyWS after it became stale so
	// `jj workspace update-stale` preserves it in a divergent sibling commit.
	require.NoError(t, os.WriteFile(filepath.Join(dirtyWS, "notes.txt"), []byte("unrecorded edit\n"), 0o644))

	now := time.Now()
	st := store.NewWithDir(t.TempDir())
	require.NoError(t, st.MutateState(func(s *store.State) (bool, error) {
		// Live agent rooted at the effort parent directory of agentWS.
		s.AgentSessions["sess-active"] = store.AgentSession{
			ID:           "sess-active",
			Tool:         "claude",
			Source:       store.SourceHook,
			WorktreePath: filepath.Dir(agentWS),
			LastActivity: now.Add(-2 * time.Minute),
		}
		// Expired inferred session (LivenessGone) must NOT block update-stale.
		s.AgentSessions["sess-gone"] = store.AgentSession{
			ID:           "sess-gone",
			Tool:         "claude",
			Source:       store.SourceInferred,
			WorktreePath: expiredAgentWS,
			LastActivity: now.Add(-2 * time.Hour),
		}
		return true, nil
	}))

	var buf bytes.Buffer
	res, err := runDoctorFix(f.JJ, st, f.Cfg, doctorFixOpts{
		Now:         func() time.Time { return now },
		AgentPolicy: store.AgentPolicy{Window: 10 * time.Minute, MaxAge: 24 * time.Hour},
		Out:         &buf,
	})
	require.NoError(t, err)

	byPath := map[string]staleFixOutcome{}
	for _, o := range res.StaleOutcomes {
		byPath[canonicalPath(o.Fix.Path)] = o
	}
	require.Len(t, byPath, 4)

	// 1. Clean stale workspace updated cleanly with no divergent edits.
	cleanOut := byPath[canonicalPath(cleanWS)]
	assert.True(t, cleanOut.Updated)
	assert.Empty(t, cleanOut.DivergentCommit)
	stClean, err := f.JJ.CheckWorkingCopyStale(cleanWS, "", "")
	require.NoError(t, err)
	assert.False(t, stClean.Stale)

	// 2. Workspace covered by a live agent session was skipped and remains stale.
	agentOut := byPath[canonicalPath(agentWS)]
	assert.True(t, agentOut.Skipped)
	assert.False(t, agentOut.Updated)
	assert.Contains(t, agentOut.Fix.SkipReason, "live claude session sess-active")
	stAgent, err := f.JJ.CheckWorkingCopyStale(agentWS, "", "")
	require.NoError(t, err)
	assert.True(t, stAgent.Stale)

	// 3. Workspace with only an expired (gone) agent session was updated.
	expiredOut := byPath[canonicalPath(expiredAgentWS)]
	assert.True(t, expiredOut.Updated)
	assert.False(t, expiredOut.Skipped)
	stExpired, err := f.JJ.CheckWorkingCopyStale(expiredAgentWS, "", "")
	require.NoError(t, err)
	assert.False(t, stExpired.Stale)

	// 4. Stale workspace with unsnapshotted edits was updated and reported its
	// divergent commit ID.
	dirtyOut := byPath[canonicalPath(dirtyWS)]
	assert.True(t, dirtyOut.Updated)
	assert.NotEmpty(t, dirtyOut.DivergentCommit, "unsnapshotted edits preserved by UpdateStale must be reported with commit ID")
	assert.Contains(t, buf.String(), dirtyOut.DivergentCommit)
	assert.Contains(t, buf.String(), "preserved unsnapshotted edits in divergent commit")
	stDirty, err := f.JJ.CheckWorkingCopyStale(dirtyWS, "", "")
	require.NoError(t, err)
	assert.False(t, stDirty.Stale)
}
