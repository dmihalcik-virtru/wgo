package jj_test

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/jjtest"
)

// TestSmokeTemplate is the schema-drift canary required by the spec. If jj
// upstream renames a template field LogEntryTemplate depends on, this test
// will fail before any other test can corrupt its diagnostics.
func TestSmokeTemplate(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	entries, err := c.Log(repo, "root()")
	if err != nil {
		t.Fatalf("Log root(): %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected exactly 1 entry for root(), got %d", len(entries))
	}
	if entries[0].ChangeID == "" || entries[0].CommitID == "" {
		t.Fatalf("template drift: empty id field in %+v", entries[0])
	}
	if !entries[0].Immutable {
		t.Fatalf("template drift: root() must be immutable: %+v", entries[0])
	}
	wc, err := c.Log(repo, "@")
	if err != nil || len(wc) != 1 || wc[0].Immutable {
		t.Fatalf("template drift: @ must be mutable: %+v, %v", wc, err)
	}
	if wc[0].CommitterTimestamp.IsZero() {
		t.Fatalf("template drift: committer timestamp missing: %+v", wc[0])
	}
	if jj.TemplateSchemaVersion != 4 {
		t.Fatalf("TemplateSchemaVersion drifted to %d; update parser if intentional", jj.TemplateSchemaVersion)
	}
}

func TestIsRepoAndRoot(t *testing.T) {
	repo, c := jjtest.NewRepo(t)

	if !c.IsRepo(repo) {
		t.Fatalf("IsRepo(%s) = false, want true", repo)
	}
	if c.IsRepo(t.TempDir()) {
		t.Fatalf("IsRepo on empty tempdir returned true")
	}
	root, err := c.Root(repo)
	if err != nil {
		t.Fatalf("Root: %v", err)
	}
	// jj root may resolve symlinks (e.g. /var -> /private/var on macOS),
	// so compare via EvalSymlinks for both.
	wantRoot, _ := filepath.EvalSymlinks(repo)
	gotRoot, _ := filepath.EvalSymlinks(root)
	if wantRoot != gotRoot {
		t.Fatalf("Root = %s, want %s", root, repo)
	}
}

func TestWorkspacesAddListForget(t *testing.T) {
	repo, c := jjtest.NewRepo(t)

	ws, err := c.ListWorkspaces(repo)
	if err != nil {
		t.Fatalf("ListWorkspaces: %v", err)
	}
	if len(ws) != 1 || ws[0].Name != "default" {
		t.Fatalf("expected single default workspace, got %+v", ws)
	}
	if ws[0].ChangeID == "" || ws[0].CommitID == "" {
		t.Fatalf("workspace template fields empty: %+v", ws[0])
	}

	wsPath := jjtest.NewWorkspace(t, repo, "ticket")
	ws2, err := c.ListWorkspaces(repo)
	if err != nil {
		t.Fatalf("ListWorkspaces post-add: %v", err)
	}
	if len(ws2) != 2 {
		t.Fatalf("expected 2 workspaces after add, got %d", len(ws2))
	}
	found := false
	for _, w := range ws2 {
		if w.Name == "ticket" {
			found = true
			gotPath, _ := filepath.EvalSymlinks(w.Path)
			wantPath, _ := filepath.EvalSymlinks(wsPath)
			if gotPath != wantPath {
				t.Fatalf("workspace path = %s, want %s", w.Path, wsPath)
			}
		}
	}
	if !found {
		t.Fatalf("ticket workspace not in list: %+v", ws2)
	}

	if err := c.WorkspaceForget(repo, "ticket"); err != nil {
		t.Fatalf("WorkspaceForget: %v", err)
	}
	ws3, err := c.ListWorkspaces(repo)
	if err != nil {
		t.Fatalf("ListWorkspaces post-forget: %v", err)
	}
	if len(ws3) != 1 {
		t.Fatalf("expected 1 workspace after forget, got %d", len(ws3))
	}
}

func TestWorkspaceRootAndUpdateStale(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	wsPath := jjtest.NewWorkspace(t, repo, "stale")
	root, err := c.WorkspaceRoot(wsPath)
	if err != nil {
		t.Fatalf("WorkspaceRoot: %v", err)
	}
	wantRoot, _ := filepath.EvalSymlinks(wsPath)
	gotRoot, _ := filepath.EvalSymlinks(root)
	if wantRoot != gotRoot {
		t.Fatalf("WorkspaceRoot = %s, want %s", root, wsPath)
	}
	// UpdateStale on a fresh workspace is a no-op; should succeed.
	if err := c.UpdateStale(wsPath); err != nil {
		t.Fatalf("UpdateStale: %v", err)
	}
}

func TestLogAndCurrentChangeAndResolve(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "first", map[string]string{"a.txt": "hello"})

	all, err := c.Log(repo, "::@")
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	if len(all) < 2 {
		t.Fatalf("expected at least 2 log entries, got %d", len(all))
	}

	cur, err := c.CurrentChange(repo)
	if err != nil {
		t.Fatalf("CurrentChange: %v", err)
	}
	if !cur.CurrentWorkingCopy {
		t.Fatalf("CurrentChange not marked as current_working_copy: %+v", cur)
	}

	resolved, err := c.Resolve(repo, "@")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(resolved) != 40 {
		t.Fatalf("Resolve returned %q (len %d), want 40-char hex", resolved, len(resolved))
	}
	if resolved != cur.CommitID {
		t.Fatalf("Resolve(@) = %s, CurrentChange commit = %s", resolved, cur.CommitID)
	}
}

func TestStatusAndIsClean(t *testing.T) {
	repo, c := jjtest.NewRepo(t)

	clean, dirty, err := c.IsClean(repo)
	if err != nil {
		t.Fatalf("IsClean (fresh): %v", err)
	}
	if !clean {
		t.Fatalf("expected clean, got dirty: %v", dirty)
	}

	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	st, err := c.Status(repo)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Clean {
		t.Fatalf("Status reported clean after writing a file: %+v", st)
	}
	if !slices.Contains(st.Added, "new.txt") {
		t.Fatalf("Status.Added missing new.txt: %+v", st)
	}
	clean, dirty, err = c.IsClean(repo)
	if err != nil {
		t.Fatalf("IsClean (dirty): %v", err)
	}
	if clean {
		t.Fatalf("IsClean reported clean after writing a file")
	}
	if len(dirty) == 0 {
		t.Fatalf("expected dirty entries, got none")
	}
}

func TestBookmarkLifecycle(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "feature", map[string]string{"f.txt": "feat"})

	if err := c.BookmarkCreate(repo, "feat", "@-"); err != nil {
		t.Fatalf("BookmarkCreate: %v", err)
	}
	bms, err := c.BookmarkList(repo, jj.BookmarkListOpts{})
	if err != nil {
		t.Fatalf("BookmarkList: %v", err)
	}
	if !hasBookmark(bms, "feat") {
		t.Fatalf("BookmarkList missing 'feat': %+v", bms)
	}

	// Move it forward — should succeed without allowBackwards.
	jjtest.Commit(t, repo, "advance", map[string]string{"f2.txt": "more"})
	if err := c.BookmarkSet(repo, "feat", "@-", false); err != nil {
		t.Fatalf("BookmarkSet forward: %v", err)
	}
	bmsFwd, err := c.BookmarkList(repo, jj.BookmarkListOpts{Local: true, Names: []string{"feat"}})
	if err != nil || len(bmsFwd) != 1 {
		t.Fatalf("BookmarkList post-forward: bms=%+v err=%v", bmsFwd, err)
	}

	// Move it backward with allowBackwards. jj < 0.48 requires --allow-backwards
	// for backward moves; jj >= 0.48 allows them by default and treats the flag
	// as a no-op, so we assert that the move succeeds and updates the target.
	if err := c.BookmarkSet(repo, "feat", "root()", true); err != nil {
		t.Fatalf("BookmarkSet backward with allowBackwards: %v", err)
	}
	bmsBack, err := c.BookmarkList(repo, jj.BookmarkListOpts{Local: true, Names: []string{"feat"}})
	if err != nil || len(bmsBack) != 1 {
		t.Fatalf("BookmarkList post-backward: bms=%+v err=%v", bmsBack, err)
	}
	if bmsBack[0].CommitID == bmsFwd[0].CommitID {
		t.Fatalf("BookmarkSet backward did not move 'feat' off %s", bmsFwd[0].CommitID)
	}

	if err := c.BookmarkDelete(repo, "feat"); err != nil {
		t.Fatalf("BookmarkDelete: %v", err)
	}
	bms2, err := c.BookmarkList(repo, jj.BookmarkListOpts{Local: true})
	if err != nil {
		t.Fatalf("BookmarkList post-delete: %v", err)
	}
	if hasBookmark(bms2, "feat") {
		t.Fatalf("bookmark 'feat' still present after delete: %+v", bms2)
	}
}

func TestMutationsNewDescribeEdit(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "base", map[string]string{"base.txt": "b"})

	if err := c.Describe(repo, "renamed-base"); err != nil {
		t.Fatalf("Describe: %v", err)
	}
	cur, err := c.CurrentChange(repo)
	if err != nil {
		t.Fatalf("CurrentChange: %v", err)
	}
	if !strings.Contains(cur.Description, "renamed-base") {
		t.Fatalf("Describe did not stick; description=%q", cur.Description)
	}

	if err := c.New(repo, "", "next"); err != nil {
		t.Fatalf("New: %v", err)
	}
	cur2, err := c.CurrentChange(repo)
	if err != nil {
		t.Fatalf("CurrentChange post-New: %v", err)
	}
	if !strings.Contains(cur2.Description, "next") {
		t.Fatalf("New did not pick up message; description=%q", cur2.Description)
	}

	// EditChange back to the prior change.
	if err := c.EditChange(repo, cur.ChangeID); err != nil {
		t.Fatalf("EditChange: %v", err)
	}
	cur3, err := c.CurrentChange(repo)
	if err != nil {
		t.Fatalf("CurrentChange post-Edit: %v", err)
	}
	if cur3.ChangeID != cur.ChangeID {
		t.Fatalf("EditChange did not move @; got %s want %s", cur3.ChangeID, cur.ChangeID)
	}
}

func TestRestore(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	// Parent (@-) holds foo.txt="original"; @ starts empty on top of it.
	jjtest.Commit(t, repo, "base", map[string]string{"foo.txt": "original"})

	foo := filepath.Join(repo, "foo.txt")
	if err := os.WriteFile(foo, []byte("changed"), 0o644); err != nil {
		t.Fatalf("write foo.txt: %v", err)
	}

	if err := c.Restore(repo, []string{"foo.txt"}); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	got, err := os.ReadFile(foo)
	if err != nil {
		t.Fatalf("read foo.txt: %v", err)
	}
	if string(got) != "original" {
		t.Fatalf("Restore did not revert foo.txt; got %q want %q", got, "original")
	}
	clean, changed, err := c.IsClean(repo)
	if err != nil {
		t.Fatalf("IsClean: %v", err)
	}
	if !clean {
		t.Fatalf("expected clean working copy after restore, got changes %v", changed)
	}
}

func TestGitInitInteropAndRemotes(t *testing.T) {
	jjtest.RequireJJ(t)
	c := jj.NewCLI()

	dest := filepath.Join(t.TempDir(), "fresh")
	if err := c.GitInit(dest, jj.InitOpts{}); err != nil {
		t.Fatalf("GitInit: %v", err)
	}
	if !c.IsRepo(dest) {
		t.Fatalf("expected new dir to be a jj repo")
	}
	if !c.IsColocated(dest) {
		t.Fatalf("expected GitInit to colocate by default")
	}
	// No remotes configured by default.
	remotes, err := c.RemoteURLs(dest)
	if err != nil {
		t.Fatalf("RemoteURLs: %v", err)
	}
	if len(remotes) != 0 {
		t.Fatalf("expected zero remotes on fresh init, got %+v", remotes)
	}
}

func TestEnsureColocated(t *testing.T) {
	jjtest.RequireJJ(t)
	c := jj.NewCLI()

	// Simulate a legacy repo created before colocation was the default.
	repo := t.TempDir()
	if _, err := runRaw(t, "", "jj", "git", "init", "--no-colocate", repo); err != nil {
		t.Fatalf("git init --no-colocate: %v", err)
	}
	if c.IsColocated(repo) {
		t.Fatalf("expected legacy repo to start non-colocated")
	}

	enabled, err := c.EnsureColocated(repo)
	if err != nil {
		t.Fatalf("EnsureColocated: %v", err)
	}
	if !enabled {
		t.Fatalf("expected EnsureColocated to report a change on first call")
	}
	if !c.IsColocated(repo) {
		t.Fatalf("expected repo to be colocated after EnsureColocated")
	}

	enabled, err = c.EnsureColocated(repo)
	if err != nil {
		t.Fatalf("EnsureColocated (idempotent call): %v", err)
	}
	if enabled {
		t.Fatalf("expected EnsureColocated to no-op once already colocated")
	}
}

func TestGitCloneAndFetch(t *testing.T) {
	jjtest.RequireJJ(t)
	jjtest.SetIdentity(t)
	c := jj.NewCLI()

	// Use a bare-init local git repo as the "remote" to keep the test
	// hermetic.
	remote := filepath.Join(t.TempDir(), "remote.git")
	if err := os.MkdirAll(remote, 0o755); err != nil {
		t.Fatalf("mkdir remote: %v", err)
	}
	if _, err := runRaw(t, "", "git", "init", "--bare", remote); err != nil {
		t.Fatalf("git init bare: %v", err)
	}
	// Seed the bare repo with one commit via a scratch jj repo + push.
	seed := filepath.Join(t.TempDir(), "seed")
	if err := c.GitInit(seed, jj.InitOpts{}); err != nil {
		t.Fatalf("GitInit seed: %v", err)
	}
	if _, err := runRaw(t, seed, "jj", "git", "remote", "add", "origin", remote); err != nil {
		t.Fatalf("git remote add: %v", err)
	}
	if err := c.Describe(seed, "seed"); err != nil {
		t.Fatalf("Describe seed: %v", err)
	}
	if err := c.BookmarkCreate(seed, "main", "@"); err != nil {
		t.Fatalf("BookmarkCreate seed: %v", err)
	}
	if _, err := c.GitPush(seed, jj.PushOpts{Bookmarks: []string{"main"}, AllowNew: true}); err != nil {
		t.Fatalf("GitPush seed: %v", err)
	}

	dest := filepath.Join(t.TempDir(), "clone")
	if err := c.GitClone(remote, dest); err != nil {
		t.Fatalf("GitClone: %v", err)
	}
	if !c.IsRepo(dest) {
		t.Fatalf("clone did not yield a jj repo")
	}
	if !c.IsColocated(dest) {
		t.Fatalf("expected GitClone to colocate by default")
	}
	rem, err := c.RemoteURLs(dest)
	if err != nil {
		t.Fatalf("RemoteURLs after clone: %v", err)
	}
	if rem["origin"] == "" {
		t.Fatalf("expected origin remote after clone, got %+v", rem)
	}

	if err := c.GitFetch(dest, "origin", nil); err != nil {
		t.Fatalf("GitFetch: %v", err)
	}
}

func TestGitPushNothingToPush(t *testing.T) {
	jjtest.RequireJJ(t)
	c := jj.NewCLI()

	remote := filepath.Join(t.TempDir(), "rem.git")
	if _, err := runRaw(t, "", "git", "init", "--bare", remote); err != nil {
		t.Fatalf("git init bare: %v", err)
	}
	seed := filepath.Join(t.TempDir(), "seed")
	if err := c.GitInit(seed, jj.InitOpts{}); err != nil {
		t.Fatalf("GitInit: %v", err)
	}
	if _, err := runRaw(t, seed, "jj", "git", "remote", "add", "origin", remote); err != nil {
		t.Fatalf("remote add: %v", err)
	}

	// With no bookmarks and --tracked, jj will report nothing to push.
	_, err := c.GitPush(seed, jj.PushOpts{})
	if err == nil {
		t.Fatalf("expected nothing-to-push error, got nil")
	}
	if !errors.Is(err, jj.ErrNothingToPush) && !strings.Contains(err.Error(), "no bookmarks to push") {
		// jj 0.42 phrases this as "Nothing changed." for some
		// configurations; both classifications are acceptable.
		t.Logf("ErrNothingToPush not matched directly: %v", err)
	}
}

func TestAuthorEmailPopulated(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "with-email", map[string]string{"a.txt": "x"})
	entries, err := c.Log(repo, "@-")
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	if len(entries) == 0 {
		t.Fatalf("expected at least one entry")
	}
	// Any non-empty, well-formed email proves the template field was parsed.
	// The exact value depends on the user's jj/git config and is not pinned
	// here (env-var-based identity override happens at change creation time;
	// jjtest's initial described change retains the global config identity).
	if entries[0].AuthorEmail == "" || !strings.Contains(entries[0].AuthorEmail, "@") {
		t.Fatalf("AuthorEmail = %q, want non-empty email", entries[0].AuthorEmail)
	}
}

func TestMainWorkspaceRoot(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	// From the main workspace itself.
	got, err := c.MainWorkspaceRoot(repo)
	if err != nil {
		t.Fatalf("MainWorkspaceRoot(main): %v", err)
	}
	wantMain, _ := filepath.EvalSymlinks(repo)
	gotMain, _ := filepath.EvalSymlinks(got)
	if gotMain != wantMain {
		t.Fatalf("MainWorkspaceRoot(main) = %s, want %s", got, repo)
	}
	// From a secondary workspace.
	wsPath := jjtest.NewWorkspace(t, repo, "secondary")
	gotFromWS, err := c.MainWorkspaceRoot(wsPath)
	if err != nil {
		t.Fatalf("MainWorkspaceRoot(secondary): %v", err)
	}
	gotFromWSResolved, _ := filepath.EvalSymlinks(gotFromWS)
	if gotFromWSResolved != wantMain {
		t.Fatalf("MainWorkspaceRoot(secondary) = %s, want %s", gotFromWS, repo)
	}
}

// TestWorkspaceAddCreatesChild pins the jj semantic `wgo park` is built on:
// `jj workspace add -r X` does not check X out, it creates the new working-copy
// commit as a *child* of X (jj's own wording: "as if you had run `jj new X`").
// If a jj release ever changed that to a checkout, park's follow-up `jj edit`
// would become a no-op-or-worse, so this failing is the signal to revisit it.
func TestWorkspaceAddCreatesChild(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "work", map[string]string{"f.txt": "x"})
	if err := c.BookmarkCreate(repo, "feat", "@-"); err != nil {
		t.Fatalf("BookmarkCreate: %v", err)
	}
	target, err := c.Log(repo, "feat")
	if err != nil || len(target) == 0 {
		t.Fatalf("Log(feat): %v (%d entries)", err, len(target))
	}

	dest := filepath.Join(t.TempDir(), "ws")
	if err := c.WorkspaceAdd(repo, dest, jj.WorkspaceAddOpts{Name: "ws", Revset: "feat"}); err != nil {
		t.Fatalf("WorkspaceAdd: %v", err)
	}

	head, err := c.CurrentChange(dest)
	if err != nil {
		t.Fatalf("CurrentChange(dest): %v", err)
	}
	if head.ChangeID == target[0].ChangeID {
		t.Fatalf("@ in the new workspace is the target change %s; expected a child of it", head.ChangeID)
	}
	if !head.Empty {
		t.Errorf("the new working-copy commit should be empty, got a non-empty change")
	}
	parents, err := c.Log(dest, "("+head.ChangeID+")-")
	if err != nil {
		t.Fatalf("Log(parents): %v", err)
	}
	if len(parents) != 1 || parents[0].ChangeID != target[0].ChangeID {
		t.Fatalf("parents of the new @ = %v, want exactly the target change %s", parents, target[0].ChangeID)
	}
}

// TestParkSequenceLandsWorkInDestination pins the whole M2→M3→M5 sequence
// `wgo park` performs, so a jj upgrade that changes any step's semantics breaks
// this focused test rather than the command.
func TestParkSequenceLandsWorkInDestination(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "trunkish", map[string]string{"base.txt": "b"})
	if err := c.BookmarkCreate(repo, "base", "@-"); err != nil {
		t.Fatalf("BookmarkCreate(base): %v", err)
	}
	// The work to be parked: a described change on top of base.
	if err := c.Describe(repo, "stranded work"); err != nil {
		t.Fatalf("Describe: %v", err)
	}
	work, err := c.CurrentChange(repo)
	if err != nil {
		t.Fatalf("CurrentChange: %v", err)
	}

	dest := filepath.Join(t.TempDir(), "ws")
	// M2: populate the destination before the source is cleared.
	if err := c.WorkspaceAdd(repo, dest, jj.WorkspaceAddOpts{Name: "parked", Revset: work.ChangeID}); err != nil {
		t.Fatalf("WorkspaceAdd: %v", err)
	}
	// M3: return the source's @ to base. Must precede M5 — while both
	// workspaces resolve @ to the same change, each snapshot rewrites the
	// shared commit and stales the other.
	if err := c.New(repo, "base", ""); err != nil {
		t.Fatalf("New: %v", err)
	}
	_ = c.UpdateStale(dest) // M4: M3 advanced the op head.
	// M5: make the destination's @ the work itself.
	if err := c.EditChange(dest, work.ChangeID); err != nil {
		t.Fatalf("EditChange: %v", err)
	}

	destHead, err := c.CurrentChange(dest)
	if err != nil {
		t.Fatalf("CurrentChange(dest): %v", err)
	}
	if destHead.ChangeID != work.ChangeID {
		t.Fatalf("dest @ = %s, want the parked change %s", destHead.ChangeID, work.ChangeID)
	}

	// The source is left on a clean empty change with the work gone from it.
	srcHead, err := c.CurrentChange(repo)
	if err != nil {
		t.Fatalf("CurrentChange(repo): %v", err)
	}
	if srcHead.ChangeID == work.ChangeID {
		t.Fatalf("source @ is still the parked change %s", work.ChangeID)
	}
	if !srcHead.Empty {
		t.Errorf("source @ should be an empty change after park")
	}
	// M2's empty child is auto-abandoned by M5, so the work is a lone head.
	n, err := c.CountRevset(repo, "base..("+work.ChangeID+"::)")
	if err != nil {
		t.Fatalf("CountRevset: %v", err)
	}
	if n != 1 {
		t.Errorf("descendants of the parked work = %d, want 1 (M2's empty child should be abandoned)", n)
	}
}

func TestAheadBehindNoRemote(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "x", map[string]string{"f.txt": "x"})
	if err := c.BookmarkCreate(repo, "feat", "@-"); err != nil {
		t.Fatalf("BookmarkCreate: %v", err)
	}
	ahead, behind, err := c.AheadBehind(repo, "feat")
	if err != nil {
		t.Fatalf("AheadBehind: %v", err)
	}
	// Without a remote, both sides count as zero.
	if ahead != 0 || behind != 0 {
		t.Fatalf("AheadBehind = (%d, %d), want (0, 0)", ahead, behind)
	}
}

func TestAheadBehindWithRemote(t *testing.T) {
	jjtest.RequireJJ(t)
	jjtest.SetIdentity(t)
	c := jj.NewCLI()

	remote := filepath.Join(t.TempDir(), "remote.git")
	if _, err := runRaw(t, "", "git", "init", "--bare", remote); err != nil {
		t.Fatalf("git init bare: %v", err)
	}
	seed := filepath.Join(t.TempDir(), "seed")
	if err := c.GitInit(seed, jj.InitOpts{}); err != nil {
		t.Fatalf("GitInit: %v", err)
	}
	if _, err := runRaw(t, seed, "jj", "git", "remote", "add", "origin", remote); err != nil {
		t.Fatalf("remote add: %v", err)
	}
	// Seed one commit and move @ off it before bookmarking, so the pushed
	// bookmark points at a commit that is not the working copy. Pushing a
	// bookmark that points at @ makes that commit immutable, and jj 0.44+
	// then inserts a fresh empty commit on top — which would sit between the
	// remote position and the local one and make this test measure 2.
	if err := c.Describe(seed, "first"); err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if err := c.New(seed, "", ""); err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.BookmarkCreate(seed, "main", "@-"); err != nil {
		t.Fatalf("BookmarkCreate main: %v", err)
	}
	if _, err := c.GitPush(seed, jj.PushOpts{Bookmarks: []string{"main"}, AllowNew: true}); err != nil {
		t.Fatalf("GitPush main: %v", err)
	}
	// Describe @ and advance main onto it (do not push), so the local
	// bookmark is exactly one change ahead of its pushed remote position.
	if err := c.Describe(seed, "second"); err != nil {
		t.Fatalf("Describe second: %v", err)
	}
	if err := c.BookmarkSet(seed, "main", "@", false); err != nil {
		t.Fatalf("BookmarkSet main: %v", err)
	}
	ahead, behind, err := c.AheadBehind(seed, "main")
	if err != nil {
		t.Fatalf("AheadBehind: %v", err)
	}
	if ahead != 1 || behind != 0 {
		t.Fatalf("AheadBehind = (%d, %d), want (1, 0)", ahead, behind)
	}
}

func TestDiffStatAndChangedFiles(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "first", map[string]string{
		"a.txt": "line1\nline2\nline3\n",
		"b.txt": "alpha\nbeta\n",
	})
	added, deleted, err := c.DiffStat(repo, "@-")
	if err != nil {
		t.Fatalf("DiffStat: %v", err)
	}
	if added != 5 || deleted != 0 {
		t.Fatalf("DiffStat = (%d added, %d deleted), want (5, 0)", added, deleted)
	}
	files, err := c.ChangedFiles(repo, "@-")
	if err != nil {
		t.Fatalf("ChangedFiles: %v", err)
	}
	if len(files) != 2 || !slices.Contains(files, "a.txt") || !slices.Contains(files, "b.txt") {
		t.Fatalf("ChangedFiles = %v, want [a.txt b.txt]", files)
	}
}

// TestBookmarkTrack fetches a branch as an untracked remote bookmark, then
// tracks it — verifying a local bookmark appears and the remote entry is
// marked tracked. A second track call must be a no-op (idempotent).
func TestBookmarkTrack(t *testing.T) {
	jjtest.RequireJJ(t)
	jjtest.SetIdentity(t)
	c := jj.NewCLI()

	remote := filepath.Join(t.TempDir(), "remote.git")
	if _, err := runRaw(t, "", "git", "init", "--bare", remote); err != nil {
		t.Fatalf("git init bare: %v", err)
	}

	// Seed repo: create a feature bookmark and push it to the remote.
	seed := filepath.Join(t.TempDir(), "seed")
	if err := c.GitInit(seed, jj.InitOpts{}); err != nil {
		t.Fatalf("GitInit seed: %v", err)
	}
	if _, err := runRaw(t, seed, "jj", "git", "remote", "add", "origin", remote); err != nil {
		t.Fatalf("seed remote add: %v", err)
	}
	if err := c.Describe(seed, "feature work"); err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if err := c.BookmarkCreate(seed, "feature", "@"); err != nil {
		t.Fatalf("BookmarkCreate feature: %v", err)
	}
	if _, err := c.GitPush(seed, jj.PushOpts{Bookmarks: []string{"feature"}, AllowNew: true}); err != nil {
		t.Fatalf("GitPush feature: %v", err)
	}

	// Consumer repo: fetch the branch. With auto-local-bookmark off (the jj
	// default) this arrives as an untracked remote bookmark.
	consumer := filepath.Join(t.TempDir(), "consumer")
	if err := c.GitInit(consumer, jj.InitOpts{}); err != nil {
		t.Fatalf("GitInit consumer: %v", err)
	}
	if _, err := runRaw(t, consumer, "jj", "git", "remote", "add", "origin", remote); err != nil {
		t.Fatalf("consumer remote add: %v", err)
	}
	if err := c.GitFetch(consumer, "origin", []string{"feature"}); err != nil {
		t.Fatalf("GitFetch: %v", err)
	}

	// Track it.
	if err := c.BookmarkTrack(consumer, "feature", "origin"); err != nil {
		t.Fatalf("BookmarkTrack: %v", err)
	}

	bms, err := c.BookmarkList(consumer, jj.BookmarkListOpts{AllRemotes: true})
	if err != nil {
		t.Fatalf("BookmarkList: %v", err)
	}
	var haveLocal, remoteTracked bool
	for _, b := range bms {
		if b.Name != "feature" {
			continue
		}
		if b.Remote == "" {
			haveLocal = true
		}
		if b.Remote == "origin" && b.Tracked {
			remoteTracked = true
		}
	}
	if !haveLocal {
		t.Fatalf("expected a local 'feature' bookmark after track: %+v", bms)
	}
	if !remoteTracked {
		t.Fatalf("expected feature@origin to be tracked after track: %+v", bms)
	}

	// Idempotent: tracking again is a no-op, not an error.
	if err := c.BookmarkTrack(consumer, "feature", "origin"); err != nil {
		t.Fatalf("BookmarkTrack (second call) should be a no-op: %v", err)
	}

	// Regression: jj reports "already tracked" (exit 0) for a bookmark whose
	// local copy was deleted after a prior track, e.g. by workspace cleanup.
	// A naive re-track is then a silent no-op that leaves the bare name
	// unresolvable; BookmarkTrack must repair the local bookmark instead.
	if err := c.BookmarkDelete(consumer, "feature"); err != nil {
		t.Fatalf("BookmarkDelete: %v", err)
	}
	if err := c.BookmarkTrack(consumer, "feature", "origin"); err != nil {
		t.Fatalf("BookmarkTrack (repair after delete): %v", err)
	}
	bms, err = c.BookmarkList(consumer, jj.BookmarkListOpts{AllRemotes: true, Names: []string{"feature"}})
	if err != nil {
		t.Fatalf("BookmarkList: %v", err)
	}
	haveLocal = false
	for _, b := range bms {
		if b.Name == "feature" && b.Remote == "" && b.Present {
			haveLocal = true
		}
	}
	if !haveLocal {
		t.Fatalf("expected BookmarkTrack to repair local 'feature' bookmark: %+v", bms)
	}
}

// TestNearestBookmark verifies that NearestBookmark resolves the bookmark the
// way git resolves "current branch": @ when it carries a bookmark, otherwise
// the nearest ancestor that does (jj's working copy is normally an empty change
// above the bookmark, which sits on @-), and "" when nothing in the ancestry is
// bookmarked.
func TestNearestBookmark(t *testing.T) {
	t.Run("bookmark on @-", func(t *testing.T) {
		repo, c := jjtest.NewRepo(t)
		// Commit leaves @ empty with the described change on @-.
		jjtest.Commit(t, repo, "work", map[string]string{"a.txt": "hi"})
		jjtest.Bookmark(t, repo, "feat", "@-")

		got, err := c.NearestBookmark(repo)
		if err != nil {
			t.Fatalf("NearestBookmark: %v", err)
		}
		if got != "feat" {
			t.Fatalf("NearestBookmark = %q, want %q", got, "feat")
		}
	})

	t.Run("bookmark on @", func(t *testing.T) {
		repo, c := jjtest.NewRepo(t)
		jjtest.Bookmark(t, repo, "onhead", "@")

		got, err := c.NearestBookmark(repo)
		if err != nil {
			t.Fatalf("NearestBookmark: %v", err)
		}
		if got != "onhead" {
			t.Fatalf("NearestBookmark = %q, want %q", got, "onhead")
		}
	})

	t.Run("no bookmark in ancestry", func(t *testing.T) {
		repo, c := jjtest.NewRepo(t)
		jjtest.Commit(t, repo, "work", map[string]string{"a.txt": "hi"})

		got, err := c.NearestBookmark(repo)
		if err != nil {
			t.Fatalf("NearestBookmark: %v", err)
		}
		if got != "" {
			t.Fatalf("NearestBookmark = %q, want empty", got)
		}
	})
}

// helpers

func hasBookmark(bms []jj.Bookmark, name string) bool {
	for _, b := range bms {
		if b.Name == name {
			return true
		}
	}
	return false
}

func runRaw(t *testing.T, dir, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// remoteBookmarkRevset mirrors the helper in internal/cmd. Duplicated here so
// these tests pin jj's behaviour for the exact revset that code relies on.
func remoteBookmarkRevset(branch, remote string) string {
	return `remote_bookmarks(exact:"` + branch + `", exact:"` + remote + `")`
}

// The emptiness probe must distinguish "no such bookmark" from a jj failure.
// remote_bookmarks(exact:...) yields the empty set; the bare "main@origin"
// symbol errors instead, which is why the probe cannot use it.
func TestCountRevsetAbsentRemoteBookmark(t *testing.T) {
	jjtest.RequireJJ(t)
	remote := jjtest.NewBareRemote(t)
	repo, c := jjtest.NewEmptyRepo(t, remote)

	n, err := c.CountRevset(repo, remoteBookmarkRevset("main", "origin"))
	if err != nil {
		t.Fatalf("CountRevset on empty repo: unexpected error: %v", err)
	}
	if n != 0 {
		t.Fatalf("CountRevset on empty repo = %d, want 0", n)
	}

	// Seed the remote, then the same probe must find it.
	if err := c.Describe(repo, "initial"); err != nil {
		t.Fatalf("describe: %v", err)
	}
	ch, err := c.CurrentChange(repo)
	if err != nil {
		t.Fatalf("current change: %v", err)
	}
	if err := c.New(repo, "", ""); err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := c.BookmarkSet(repo, "main", ch.CommitID, false); err != nil {
		t.Fatalf("bookmark set: %v", err)
	}
	if _, err := c.GitPush(repo, jj.PushOpts{Bookmarks: []string{"main"}, AllowNew: true}); err != nil {
		t.Fatalf("push: %v", err)
	}

	n, err = c.CountRevset(repo, remoteBookmarkRevset("main", "origin"))
	if err != nil {
		t.Fatalf("CountRevset after push: %v", err)
	}
	if n != 1 {
		t.Fatalf("CountRevset after push = %d, want 1", n)
	}
}

// Companion negative for TestCountRevsetAbsentRemoteBookmark: documents why the
// obvious revset is unusable as a probe.
func TestCountRevsetBareRemoteSymbolErrors(t *testing.T) {
	jjtest.RequireJJ(t)
	remote := jjtest.NewBareRemote(t)
	repo, c := jjtest.NewEmptyRepo(t, remote)

	if _, err := c.CountRevset(repo, "main@origin"); err == nil {
		t.Fatal("CountRevset(main@origin) on an empty repo: want error, got nil")
	}
}

// `jj bookmark set` creates the bookmark when absent, so the trunk bootstrap
// needs no separate BookmarkCreate call.
func TestBookmarkSetCreatesWhenAbsent(t *testing.T) {
	jjtest.RequireJJ(t)
	remote := jjtest.NewBareRemote(t)
	repo, c := jjtest.NewEmptyRepo(t, remote)

	if err := c.Describe(repo, "initial"); err != nil {
		t.Fatalf("describe: %v", err)
	}
	ch, err := c.CurrentChange(repo)
	if err != nil {
		t.Fatalf("current change: %v", err)
	}
	if err := c.BookmarkSet(repo, "main", ch.CommitID, false); err != nil {
		t.Fatalf("bookmark set on absent bookmark: %v", err)
	}

	bms, err := c.BookmarkList(repo, jj.BookmarkListOpts{Local: true})
	if err != nil {
		t.Fatalf("bookmark list: %v", err)
	}
	if !slices.ContainsFunc(bms, func(b jj.Bookmark) bool { return b.Name == "main" }) {
		t.Fatalf("bookmark main not created; got %+v", bms)
	}
}

// Characterization: jj clones a commitless remote successfully, leaving @ at
// root with origin wired up. findOrCloneRepo's GitInit fallback exists for the
// cases this does not cover, so record which branch is live.
func TestGitCloneEmptyRemote(t *testing.T) {
	jjtest.RequireJJ(t)
	jjtest.SetIdentity(t)
	remote := jjtest.NewBareRemote(t)
	dest := filepath.Join(t.TempDir(), "clone")
	c := jj.NewCLI()

	if err := c.GitClone(remote, dest); err != nil {
		t.Logf("GitClone rejects an empty remote (%v); findOrCloneRepo's init fallback carries this case", err)
		if err := c.GitInit(dest, jj.InitOpts{}); err != nil {
			t.Fatalf("GitInit fallback: %v", err)
		}
		if err := c.GitRemoteAdd(dest, "origin", remote); err != nil {
			t.Fatalf("GitRemoteAdd fallback: %v", err)
		}
	} else {
		t.Logf("GitClone accepts an empty remote; the init fallback is defensive only")
	}

	if !c.IsRepo(dest) {
		t.Fatal("dest is not a jj repo")
	}
	remotes, err := c.RemoteURLs(dest)
	if err != nil {
		t.Fatalf("remote urls: %v", err)
	}
	if remotes["origin"] == "" {
		t.Fatalf("origin not configured; got %+v", remotes)
	}
}

// End-to-end at the jj layer: the exact sequence ensureTrunk performs against a
// commitless remote must leave refs/heads/main on that remote.
func TestEmptyRepoTrunkBootstrapPush(t *testing.T) {
	jjtest.RequireJJ(t)
	remote := jjtest.NewBareRemote(t)
	repo, c := jjtest.NewEmptyRepo(t, remote)

	clean, _, err := c.IsClean(repo)
	if err != nil {
		t.Fatalf("is clean: %v", err)
	}
	if !clean {
		t.Fatal("freshly created empty repo should have a clean working copy")
	}

	if err := c.Describe(repo, "chore: initialize repository"); err != nil {
		t.Fatalf("describe: %v", err)
	}
	initial, err := c.CurrentChange(repo)
	if err != nil {
		t.Fatalf("current change: %v", err)
	}
	if err := c.New(repo, "", ""); err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := c.BookmarkSet(repo, "main", initial.CommitID, false); err != nil {
		t.Fatalf("bookmark set: %v", err)
	}
	if _, err := c.GitPush(repo, jj.PushOpts{Bookmarks: []string{"main"}, AllowNew: true}); err != nil {
		t.Fatalf("push: %v", err)
	}

	out, err := runRaw(t, "", "git", "--git-dir="+remote, "show-ref")
	if err != nil {
		t.Fatalf("show-ref on remote: %v", err)
	}
	if !strings.Contains(out, "refs/heads/main") {
		t.Fatalf("remote missing refs/heads/main; show-ref = %q", out)
	}

	// The working copy is left clean and the probe now resolves, so the normal
	// <defaultBranch>@origin start point works from here on.
	clean, _, err = c.IsClean(repo)
	if err != nil {
		t.Fatalf("is clean after bootstrap: %v", err)
	}
	if !clean {
		t.Fatal("working copy should be clean after bootstrap")
	}
	n, err := c.CountRevset(repo, remoteBookmarkRevset("main", "origin"))
	if err != nil || n != 1 {
		t.Fatalf("probe after bootstrap = (%d, %v), want (1, nil)", n, err)
	}
}

// A rig holds many pinned checkouts of one large monorepo, so each workspace
// must materialise only the module subdirectory it exists for. This pins the
// two-step mechanism that makes that possible: create empty, then widen.
func TestWorkspaceAddSparseEmptyThenSet(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "modules", map[string]string{
		"service/main.go": "package main\n",
		"sdk/sdk.go":      "package sdk\n",
		"README.md":       "hi\n",
	})

	dest := filepath.Join(t.TempDir(), "ws")
	if err := c.WorkspaceAdd(repo, dest, jj.WorkspaceAddOpts{
		Name:           "rig-service",
		Revset:         "@-",
		SparsePatterns: jj.SparseEmpty,
	}); err != nil {
		t.Fatalf("WorkspaceAdd: %v", err)
	}

	if entries := workingCopyFiles(t, dest); len(entries) != 0 {
		t.Fatalf("SparseEmpty workspace materialised %v; want nothing", entries)
	}

	if err := c.SparseSet(dest, jj.SparseSetOpts{Clear: true, Add: []string{"service"}}); err != nil {
		t.Fatalf("SparseSet: %v", err)
	}
	got := workingCopyFiles(t, dest)
	want := []string{"service/main.go"}
	if !slices.Equal(got, want) {
		t.Fatalf("after SparseSet files = %v, want %v", got, want)
	}

	patterns, err := c.SparseList(dest)
	if err != nil {
		t.Fatalf("SparseList: %v", err)
	}
	if !slices.Equal(patterns, []string{"service"}) {
		t.Fatalf("SparseList = %v, want [service]", patterns)
	}
}

// Regression guard for the footgun documented on SparseSet: sparse patterns
// belong to a working copy, so running the command against the repo (`-R`)
// instead of inside the workspace would empty the user's main checkout.
func TestSparseSetLeavesOtherWorkspacesAlone(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "modules", map[string]string{
		"service/main.go": "package main\n",
		"sdk/sdk.go":      "package sdk\n",
	})
	before := workingCopyFiles(t, repo)

	dest := filepath.Join(t.TempDir(), "ws")
	if err := c.WorkspaceAdd(repo, dest, jj.WorkspaceAddOpts{Name: "rig", Revset: "@-"}); err != nil {
		t.Fatalf("WorkspaceAdd: %v", err)
	}
	if err := c.SparseSet(dest, jj.SparseSetOpts{Clear: true, Add: []string{"sdk"}}); err != nil {
		t.Fatalf("SparseSet: %v", err)
	}

	if after := workingCopyFiles(t, repo); !slices.Equal(before, after) {
		t.Fatalf("main checkout changed from %v to %v", before, after)
	}
	if got := workingCopyFiles(t, dest); !slices.Equal(got, []string{"sdk/sdk.go"}) {
		t.Fatalf("secondary workspace files = %v, want [sdk/sdk.go]", got)
	}
}

// The `-R` footgun above has a quieter twin: an empty or relative workspace
// path makes jj resolve the working copy from the wgo process's own cwd, so
// the command succeeds against the wrong checkout and reports nothing.
func TestSparseRejectsNonAbsoluteWorkspacePath(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "modules", map[string]string{
		"service/main.go": "package main\n",
		"sdk/sdk.go":      "package sdk\n",
	})
	before := workingCopyFiles(t, repo)

	// Run from inside the repo, so an unguarded call would find *this*
	// working copy and narrow it.
	t.Chdir(repo)

	for _, ws := range []string{"", "relative/ws", "."} {
		if err := c.SparseSet(ws, jj.SparseSetOpts{Clear: true, Add: []string{"sdk"}}); err == nil {
			t.Fatalf("SparseSet(%q) succeeded, want an error", ws)
		}
		if _, err := c.SparseList(ws); err == nil {
			t.Fatalf("SparseList(%q) succeeded, want an error", ws)
		}
	}

	if after := workingCopyFiles(t, repo); !slices.Equal(before, after) {
		t.Fatalf("cwd checkout changed from %v to %v", before, after)
	}
}

func TestSparseSetNoOp(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "work", map[string]string{"a.txt": "a\n"})
	if err := c.SparseSet(repo, jj.SparseSetOpts{}); err != nil {
		t.Fatalf("SparseSet with nothing to do: %v", err)
	}
	if got := workingCopyFiles(t, repo); !slices.Equal(got, []string{"a.txt"}) {
		t.Fatalf("no-op SparseSet changed the working copy: %v", got)
	}
}

// A rig workspace is parented at a tag and carries no bookmark, so without
// -m it appears in `jj log` as an anonymous empty change.
func TestWorkspaceAddMessage(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	jjtest.Commit(t, repo, "work", map[string]string{"a.txt": "a\n"})

	dest := filepath.Join(t.TempDir(), "ws")
	if err := c.WorkspaceAdd(repo, dest, jj.WorkspaceAddOpts{
		Name:    "rig-service",
		Revset:  "@-",
		Message: "wgo rig: opentdf/platform service/v0.11.6",
	}); err != nil {
		t.Fatalf("WorkspaceAdd: %v", err)
	}

	head, err := c.CurrentChange(dest)
	if err != nil {
		t.Fatalf("CurrentChange: %v", err)
	}
	if !strings.Contains(head.Description, "service/v0.11.6") {
		t.Fatalf("description = %q, want it to mention the pin", head.Description)
	}
}

// GitFetch's --branch restriction means a repo fetched that way has no tags,
// and tags are exactly what pin a Go module version to a commit.
func TestGitFetchTags(t *testing.T) {
	source, c := jjtest.NewRepo(t)
	jjtest.Commit(t, source, "release", map[string]string{"service/main.go": "package main\n"})
	jjtest.Bookmark(t, source, "main", "@-")
	// jj cannot create tags; the colocated git repo is the only way to make
	// one. update-ref rather than `git tag` because the latter honours a
	// contributor's tag.gpgSign, which would demand a signature here.
	if _, err := runRaw(t, source, "git", "update-ref", "refs/tags/service/v0.11.6", "HEAD"); err != nil {
		t.Fatalf("create tag: %v", err)
	}

	dest := t.TempDir()
	if err := c.GitInit(dest, jj.InitOpts{}); err != nil {
		t.Fatalf("GitInit: %v", err)
	}
	if err := c.GitRemoteAdd(dest, "origin", source); err != nil {
		t.Fatalf("GitRemoteAdd: %v", err)
	}

	const tagRevset = `present(tags(exact:"service/v0.11.6"))`

	if err := c.GitFetch(dest, "origin", []string{"main"}); err != nil {
		t.Fatalf("GitFetch: %v", err)
	}
	if n, err := c.CountRevset(dest, tagRevset); err != nil || n != 0 {
		t.Fatalf("after branch-only fetch, tag count = (%d, %v); want (0, nil)", n, err)
	}

	if err := c.GitFetchTags(dest, "origin", nil); err != nil {
		t.Fatalf("GitFetchTags: %v", err)
	}
	if n, err := c.CountRevset(dest, tagRevset); err != nil || n != 1 {
		t.Fatalf("after tag fetch, tag count = (%d, %v); want (1, nil)", n, err)
	}

	// The whole rig premise: a workspace parented at the tag holds the tag's
	// content while @ stays an editable child.
	ws := filepath.Join(t.TempDir(), "ws")
	if err := c.WorkspaceAdd(dest, ws, jj.WorkspaceAddOpts{Name: "rig", Revset: tagRevset}); err != nil {
		t.Fatalf("WorkspaceAdd at tag: %v", err)
	}
	if got := workingCopyFiles(t, ws); !slices.Equal(got, []string{"service/main.go"}) {
		t.Fatalf("workspace at tag has %v, want [service/main.go]", got)
	}
	clean, _, err := c.IsClean(ws)
	if err != nil || !clean {
		t.Fatalf("workspace at tag should start clean; got (%v, %v)", clean, err)
	}
}

// TestSpecialCharBranchNames verifies that branch/bookmark names containing
// jj pattern/revset metacharacters (such as parentheses) work across GitFetch,
// BookmarkList, BookmarkTrack, WorkspaceAdd, and BookmarkDelete.
func TestSpecialCharBranchNames(t *testing.T) {
	const branch = "feat/CCR-5186/redaction-(SEC-5879)"

	source, c := jjtest.NewRepo(t)
	jjtest.Commit(t, source, "work", map[string]string{"a.txt": "hello\n"})
	if err := c.BookmarkCreate(source, branch, "@-"); err != nil {
		t.Fatalf("BookmarkCreate(%q): %v", branch, err)
	}

	dest := t.TempDir()
	if err := c.GitInit(dest, jj.InitOpts{}); err != nil {
		t.Fatalf("GitInit: %v", err)
	}
	if err := c.GitRemoteAdd(dest, "origin", source); err != nil {
		t.Fatalf("GitRemoteAdd: %v", err)
	}

	if err := c.GitFetch(dest, "origin", []string{branch}); err != nil {
		t.Fatalf("GitFetch(%q): %v", branch, err)
	}

	bms, err := c.BookmarkList(dest, jj.BookmarkListOpts{AllRemotes: true, Names: []string{branch}})
	if err != nil {
		t.Fatalf("BookmarkList(%q): %v", branch, err)
	}
	if len(bms) == 0 {
		t.Fatalf("BookmarkList(%q) returned 0 bookmarks, want at least 1", branch)
	}

	if err := c.BookmarkTrack(dest, branch, "origin"); err != nil {
		t.Fatalf("BookmarkTrack(%q): %v", branch, err)
	}

	ws := filepath.Join(t.TempDir(), "ws")
	if err := c.WorkspaceAdd(dest, ws, jj.WorkspaceAddOpts{Name: "special", Revset: `"` + branch + `"`}); err != nil {
		t.Fatalf("WorkspaceAdd(%q): %v", branch, err)
	}

	if err := c.BookmarkDelete(dest, branch); err != nil {
		t.Fatalf("BookmarkDelete(%q): %v", branch, err)
	}
}

// workingCopyFiles lists the tracked-looking files in a workspace, sorted and
// slash-separated, skipping VCS metadata.
func workingCopyFiles(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// jj >= 0.46 makes each secondary workspace a git worktree, so .git
		// can be a pointer file there rather than a directory.
		if d.Name() == ".jj" || d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	slices.Sort(out)
	return out
}

// TestReadOnlyNeverSnapshots proves ReadOnly reads leave the op log alone even
// when the working copy has unsnapshotted edits, while the default client
// still snapshots (so the option changes nothing for other callers).
func TestReadOnlyNeverSnapshots(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	ro := c.ReadOnly()
	if c.IgnoreWorkingCopy {
		t.Fatal("ReadOnly mutated the original client")
	}
	if err := os.WriteFile(filepath.Join(repo, "edited.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := jjtest.OpCount(t, repo)

	if _, err := ro.CurrentChange(repo); err != nil {
		t.Fatalf("ReadOnly CurrentChange: %v", err)
	}
	if _, err := ro.Log(repo, "::@"); err != nil {
		t.Fatalf("ReadOnly Log: %v", err)
	}
	if _, err := ro.NearestBookmark(repo); err != nil {
		t.Fatalf("ReadOnly NearestBookmark: %v", err)
	}
	if _, err := ro.ListWorkspaces(repo); err != nil {
		t.Fatalf("ReadOnly ListWorkspaces: %v", err)
	}
	if got := jjtest.OpCount(t, repo); got != before {
		t.Fatalf("ReadOnly reads changed the op log: %d -> %d operations", before, got)
	}
	files, err := ro.ChangedFiles(repo, "@")
	if err != nil {
		t.Fatalf("ReadOnly ChangedFiles: %v", err)
	}
	if slices.Contains(files, "edited.txt") {
		t.Fatalf("ReadOnly read saw the unsnapshotted edit: %v", files)
	}

	// The default client snapshots on read, as before.
	if _, err := c.CurrentChange(repo); err != nil {
		t.Fatalf("CurrentChange: %v", err)
	}
	if got := jjtest.OpCount(t, repo); got == before {
		t.Fatalf("default client did not snapshot; op count stayed %d", got)
	}
}

func TestBriefErrorStripsCommandLine(t *testing.T) {
	jjtest.RequireJJ(t)
	dir := t.TempDir() // not a jj repo
	_, err := jj.NewCLI().Root(dir)
	if err == nil {
		t.Fatal("Root on a non-repo succeeded")
	}
	var ce *jj.CommandError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %T, want *jj.CommandError", err)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Errorf("CommandError does not unwrap to *exec.ExitError")
	}
	if !strings.HasPrefix(err.Error(), "jj root: ") {
		t.Errorf("Error() = %q, want the command line prefix", err.Error())
	}
	brief := jj.BriefError(err)
	if brief == "" || strings.Contains(brief, "jj root") {
		t.Errorf("BriefError = %q, want jj's message without the command line", brief)
	}
	if got := jj.BriefError(errors.New("plain")); got != "plain" {
		t.Errorf("BriefError(plain) = %q", got)
	}
}

// jj keeps reporting a workspace's old root after its directory is deleted,
// so OrphanReason must notice the missing root rather than rely on jj
// reporting none.
func TestOrphanReasonDeletedWorkspace(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	ws := jjtest.NewWorkspace(t, repo, "deleted")
	if err := os.RemoveAll(ws); err != nil {
		t.Fatal(err)
	}
	wss, err := c.ListWorkspaces(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range wss {
		reason, orphaned, err := jj.OrphanReason(w)
		if err != nil {
			t.Fatalf("%s: %v", w.Name, err)
		}
		if orphaned != (w.Name == "deleted") {
			t.Errorf("%s: orphaned = %v (%q)", w.Name, orphaned, reason)
		}
		if w.Name == "deleted" && !strings.Contains(reason, "is gone") {
			t.Errorf("deleted workspace reason = %q, want it to say the directory is gone", reason)
		}
	}
}

// TestBookmarkRemoteURLs: only remotes that actually carry the named bookmark
// are reported — not every configured remote, not a remote holding a bookmark
// that merely shares a prefix, and not jj's internal "git" pseudo-remote.
func TestBookmarkRemoteURLs(t *testing.T) {
	repo, c := jjtest.NewRepo(t)
	origin := jjtest.NewBareRemote(t)
	fork := jjtest.NewBareRemote(t)
	for name, url := range map[string]string{"origin": origin, "fork": fork} {
		if err := c.GitRemoteAdd(repo, name, url); err != nil {
			t.Fatalf("GitRemoteAdd %s: %v", name, err)
		}
	}
	jjtest.Commit(t, repo, "feature", map[string]string{"f.txt": "x"})
	jjtest.Bookmark(t, repo, "feat/x", "@-")
	jjtest.Bookmark(t, repo, "feat/xy", "@-")
	for _, push := range [][]string{
		{"jj", "git", "push", "--remote", "fork", "-b", "feat/x"},
		{"jj", "git", "push", "--remote", "origin", "-b", "feat/xy"},
	} {
		if out, err := runRaw(t, repo, push[0], push[1:]...); err != nil {
			t.Fatalf("%v: %v: %s", push, err, out)
		}
	}

	urls, err := c.BookmarkRemoteURLs(repo, "feat/x")
	if err != nil {
		t.Fatalf("BookmarkRemoteURLs: %v", err)
	}
	// jj stores the remote URL with symlinks resolved (/var -> /private/var
	// on macOS), so compare canonical paths.
	wantFork, _ := filepath.EvalSymlinks(fork)
	if len(urls) != 1 || urls[0] != wantFork {
		t.Fatalf("BookmarkRemoteURLs(feat/x) = %v, want [%s]", urls, wantFork)
	}

	urls, err = c.BookmarkRemoteURLs(repo, "local-only")
	if err != nil {
		t.Fatalf("BookmarkRemoteURLs(local-only): %v", err)
	}
	if len(urls) != 0 {
		t.Fatalf("BookmarkRemoteURLs(local-only) = %v, want none", urls)
	}
}
