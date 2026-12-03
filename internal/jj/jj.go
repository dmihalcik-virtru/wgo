package jj

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Client is the interface every jj-aware caller in wgo depends on. It is
// intentionally jj-shaped; no concession is made to the prior git
// vocabulary. See the package-level docs in types.go for the data model.
type Client interface {
	// Discovery
	Root(path string) (string, error)
	IsRepo(path string) bool
	RemoteURLs(path string) (map[string]string, error)

	// Colocation
	IsColocated(repo string) bool
	EnsureColocated(repo string) (bool, error)

	// Workspaces
	ListWorkspaces(repo string) ([]Workspace, error)
	WorkspaceAdd(repo, dest string, opts WorkspaceAddOpts) error
	WorkspaceForget(repo, name string) error
	WorkspaceRoot(path string) (string, error)
	MainWorkspaceRoot(path string) (string, error)
	UpdateStale(workspacePath string) error
	// SparseSet and SparseList take a workspacePath — the workspace's own
	// directory — where the methods above take a repo root. The two coincide
	// for the main workspace and diverge for every other one, and passing a
	// repo root here reads or rewrites the main checkout's patterns instead.
	// Both require an absolute path and reject anything else.
	SparseSet(workspacePath string, opts SparseSetOpts) error
	SparseList(workspacePath string) ([]string, error)

	// DAG / status
	Log(repo, revset string) ([]LogEntry, error)
	CurrentChange(workspacePath string) (Change, error)
	NearestBookmark(workspacePath string) (string, error)
	Resolve(repo, revset string) (string, error)
	Status(workspacePath string) (Status, error)
	IsClean(workspacePath string) (bool, []string, error)
	AheadBehind(repo, bookmark string) (ahead, behind int, err error)
	DiffStat(repo, revset string) (added, deleted int, err error)
	ChangedFiles(repo, revset string) ([]string, error)
	DiffSummary(repo, revset string) ([]FileChange, error)
	CountRevset(repo, revset string) (int, error)

	// Bookmarks
	BookmarkList(repo string, opts BookmarkListOpts) ([]Bookmark, error)
	BookmarkSet(repo, name, revset string, allowBackwards bool) error
	BookmarkCreate(repo, name, revset string) error
	BookmarkTrack(repo, name, remote string) error
	BookmarkDelete(repo, name string) error

	// Mutations
	New(workspacePath, revset, msg string) error
	Describe(workspacePath, msg string) error
	EditChange(workspacePath, revset string) error
	Restore(workspacePath string, paths []string) error

	// Git interop
	GitInit(path string, opts InitOpts) error
	GitClone(url, dest string) error
	GitFetch(repo, remote string, refs []string) error
	GitFetchTags(repo, remote string, patterns []string) error
	GitPush(repo string, opts PushOpts) (PushResult, error)
	GitRemoteAdd(repo, name, url string) error
	GitRemoteRemove(repo, name string) error
}

// CLIClient shells out to the system `jj` binary. The binary path defaults
// to "jj" (looked up via PATH); override Binary for tests that point at a
// pinned build.
type CLIClient struct {
	// Binary is the path or name of the jj executable. Defaults to "jj".
	Binary string

	// IgnoreWorkingCopy passes jj's global --ignore-working-copy flag to
	// every invocation, so jj neither snapshots nor updates any working copy.
	// Reads then see each workspace's @ as of its last snapshot. ReadOnly
	// returns a copy with it set; it is meant for viewers (wgo dash) that
	// must not snapshot a workspace just by looking.
	IgnoreWorkingCopy bool

	// ctx cancels in-flight jj subprocesses. Nil means uncancellable, the
	// default for one-shot commands. Set it with WithContext.
	ctx context.Context
}

// interruptGrace is how long a cancelled jj gets to exit on SIGINT before it
// is killed outright.
//
// jj releases its working-copy and op-heads locks on the way out, and a repo
// left locked needs a manual `jj workspace update-stale` to recover — so the
// polite signal has to come first. The delay only matters for a jj that
// ignores SIGINT entirely; a normal one is gone in milliseconds.
const interruptGrace = 5 * time.Second

// WithContext returns a shallow copy of c whose subprocesses are cancelled
// when ctx is done.
//
// The context lives on the client rather than in every method signature
// because Client has forty of them and two commands need cancellation; the
// copy is request-scoped in the same way http.Request.WithContext is, so the
// usual objection to storing a context in a struct does not apply. It also
// keeps the SIGINT-then-kill handling below in one place instead of eight.
//
// Pass context.WithoutCancel(ctx) for cleanup work that must still run after
// the cancellation it is cleaning up after.
func (c *CLIClient) WithContext(ctx context.Context) *CLIClient {
	clone := *c
	clone.ctx = ctx
	return &clone
}

// ReadOnly returns a shallow copy of c that runs every jj command with
// --ignore-working-copy. Use it for read queries that must not snapshot a
// workspace: an ordinary jj read of a workspace with edited files records a
// snapshot operation, which a passive viewer must never cause. The copy is
// for reads only; mutations through it would act on stale working-copy state.
// c itself is unchanged, so other callers keep jj's default behaviour.
func (c *CLIClient) ReadOnly() *CLIClient {
	clone := *c
	clone.IgnoreWorkingCopy = true
	return &clone
}

// command builds the exec.Cmd for a jj invocation, wiring cancellation when
// the client carries a context.
func (c *CLIClient) command(dir string, args ...string) *exec.Cmd {
	binary := c.Binary
	if binary == "" {
		binary = "jj"
	}
	if c.IgnoreWorkingCopy {
		args = append([]string{"--ignore-working-copy"}, args...)
	}
	var cmd *exec.Cmd
	if c.ctx != nil {
		cmd = exec.CommandContext(c.ctx, binary, args...)
		// exec.CommandContext kills with SIGKILL by default, which denies jj
		// the chance to unlock the repo. Interrupt first, kill only if it
		// outstays interruptGrace.
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		cmd.WaitDelay = interruptGrace
	} else {
		cmd = exec.Command(binary, args...)
	}
	cmd.Dir = dir
	return cmd
}

// NewCLI returns a CLIClient using "jj" from PATH.
func NewCLI() *CLIClient {
	return &CLIClient{Binary: "jj"}
}

// compile-time interface satisfaction check.
var _ Client = (*CLIClient)(nil)

// runIn executes jj inside dir and returns stdout. On non-zero exit the
// returned error wraps stderr verbatim plus the joined command.
func (c *CLIClient) runIn(dir string, args ...string) (string, error) {
	cmd := c.command(dir, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// A cancelled jj reports whatever the signal did to it ("signal:
		// interrupt"), which says nothing useful. Report the cancellation.
		if ctxErr := c.ctxErr(); ctxErr != nil {
			return stdout.String(), fmt.Errorf("jj %s: %w", strings.Join(args, " "), ctxErr)
		}
		return stdout.String(), &CommandError{
			Args:   args,
			Stderr: strings.TrimSpace(stderr.String()),
			Err:    err,
		}
	}
	return stdout.String(), nil
}

// CommandError is a jj invocation that exited non-zero. Error() carries the
// command line (without the global --ignore-working-copy flag) for logs;
// Brief() is jj's own message alone, for display surfaces where a long -T
// template would bury it.
type CommandError struct {
	Args   []string
	Stderr string
	Err    error
}

func (e *CommandError) Error() string {
	return fmt.Sprintf("jj %s: %s: %v", strings.Join(e.Args, " "), e.Stderr, e.Err)
}

func (e *CommandError) Unwrap() error { return e.Err }

// Brief returns jj's stderr without the command line, falling back to the
// exit error when jj printed nothing.
func (e *CommandError) Brief() string {
	if e.Stderr != "" {
		return e.Stderr
	}
	return e.Err.Error()
}

// BriefError returns err's message with any jj command line stripped.
func BriefError(err error) string {
	var ce *CommandError
	if errors.As(err, &ce) {
		return ce.Brief()
	}
	return err.Error()
}

// ctxErr reports the client context's error, or nil when there is no context.
func (c *CLIClient) ctxErr() error {
	if c.ctx == nil {
		return nil
	}
	return c.ctx.Err()
}

// runInWorkspace is runIn for commands that act on *the working copy jj finds
// from the current directory* rather than on a repo named by `-R`.
//
// runIn treats an empty dir as "inherit the process cwd", which runR relies on.
// For a working-copy command that default is the bug: an empty or relative
// workspacePath silently retargets whichever workspace the wgo process happens
// to be running in — the developer's own checkout — and the command succeeds,
// so nothing surfaces the mistake.
func (c *CLIClient) runInWorkspace(workspacePath string, args ...string) (string, error) {
	if !filepath.IsAbs(workspacePath) {
		return "", fmt.Errorf("jj %s: workspace path must be absolute, got %q",
			strings.Join(args, " "), workspacePath)
	}
	return c.runIn(workspacePath, args...)
}

// runR runs `jj -R <repo> ...` from an arbitrary working directory, useful
// when the caller does not want jj to snapshot the cwd as a workspace.
func (c *CLIClient) runR(repo string, args ...string) (string, error) {
	full := append([]string{"-R", repo}, args...)
	return c.runIn("", full...)
}

// Root returns the workspace root for path (the directory containing .jj/).
func (c *CLIClient) Root(path string) (string, error) {
	out, err := c.runIn(path, "root")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// IsRepo reports whether path is inside a jj repo by checking for the .jj/
// directory anywhere on the way up.
func (c *CLIClient) IsRepo(path string) bool {
	cur, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	for {
		info, err := os.Stat(filepath.Join(cur, ".jj"))
		if err == nil && info.IsDir() {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

// IsColocated reports whether repo's main workspace has been colocated
// with Git (a .git directory exists at its root).
func (c *CLIClient) IsColocated(repo string) bool {
	info, err := os.Stat(filepath.Join(repo, ".git"))
	return err == nil && info.IsDir()
}

// EnsureColocated colocates repo's main workspace with Git if it isn't
// already, via `jj git colocation enable`. Only the main workspace can be
// colocated (jj rejects the command from any other workspace), so repo
// must be the main checkout path. Returns whether it changed anything, so
// callers can log only when something actually happened.
func (c *CLIClient) EnsureColocated(repo string) (bool, error) {
	if c.IsColocated(repo) {
		return false, nil
	}
	if _, err := c.runR(repo, "git", "colocation", "enable"); err != nil {
		return false, err
	}
	return true, nil
}

// RemoteURLs returns a map of remote name -> URL by parsing
// `jj git remote list`. Output format is "<name> <url>" per line.
func (c *CLIClient) RemoteURLs(path string) (map[string]string, error) {
	out, err := c.runIn(path, "git", "remote", "list")
	if err != nil {
		return nil, err
	}
	remotes := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}
		remotes[parts[0]] = parts[1]
	}
	return remotes, nil
}

// BookmarkRemoteURLs returns the URLs of the remotes that carry a bookmark
// named exactly name, in remote-name order. jj's internal "git" pseudo-remote
// (colocated repos) is skipped since it has no URL. A bookmark that exists
// only locally yields an empty slice.
func (c *CLIClient) BookmarkRemoteURLs(repo, name string) ([]string, error) {
	bms, err := c.BookmarkList(repo, BookmarkListOpts{
		AllRemotes: true,
		Names:      []string{"exact:" + strconv.Quote(name)},
	})
	if err != nil {
		return nil, err
	}
	remotes, err := c.RemoteURLs(repo)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, b := range bms {
		if b.Remote == "" || b.Remote == "git" || !b.Present {
			continue
		}
		if _, ok := remotes[b.Remote]; ok {
			names = append(names, b.Remote)
		}
	}
	sort.Strings(names)
	urls := make([]string, 0, len(names))
	for _, n := range names {
		urls = append(urls, remotes[n])
	}
	return urls, nil
}

// ListWorkspaces enumerates the workspaces attached to repo.
func (c *CLIClient) ListWorkspaces(repo string) ([]Workspace, error) {
	out, err := c.runR(repo, "workspace", "list", "-T", WorkspaceListTemplate)
	if err != nil {
		return nil, err
	}
	return ParseWorkspaces([]byte(out))
}

// WorkspaceAdd adds a workspace under dest, configured by opts.
func (c *CLIClient) WorkspaceAdd(repo, dest string, opts WorkspaceAddOpts) error {
	args := []string{"workspace", "add"}
	if opts.Name != "" {
		args = append(args, "--name", opts.Name)
	}
	if opts.Revset != "" {
		args = append(args, "-r", opts.Revset)
	}
	if opts.Message != "" {
		args = append(args, "-m", opts.Message)
	}
	if opts.SparsePatterns != "" {
		args = append(args, "--sparse-patterns", string(opts.SparsePatterns))
	}
	args = append(args, dest)
	_, err := c.runR(repo, args...)
	return err
}

// SparseSet updates which paths are materialised in the working copy at
// workspacePath (`jj sparse set`).
//
// workspacePath is the workspace's own directory, not the repo root, and must
// be absolute: sparse patterns belong to a working copy, and jj picks the
// working copy from the current directory. Running this via `-R <repo>`, or
// from the wrong cwd, rewrites some *other* workspace's patterns — typically
// the main checkout, which a `--clear --add <subdir>` narrows down to that one
// subdirectory. It does not empty the checkout, so it looks like a working
// tree rather than a mistake, and the fix is a non-obvious `jj sparse reset`.
func (c *CLIClient) SparseSet(workspacePath string, opts SparseSetOpts) error {
	args := []string{"sparse", "set"}
	if opts.Clear {
		args = append(args, "--clear")
	}
	for _, p := range opts.Add {
		args = append(args, "--add", p)
	}
	for _, p := range opts.Remove {
		args = append(args, "--remove", p)
	}
	if len(args) == 2 {
		return nil // nothing to do
	}
	_, err := c.runInWorkspace(workspacePath, args...)
	return err
}

// SparseList returns the sparse patterns currently in effect for the working
// copy at workspacePath. A full checkout reports the single pattern ".".
//
// Like SparseSet, this must run inside the workspace rather than via `-R`, so
// workspacePath is subject to the same absolute-path requirement. Reading the
// wrong workspace's patterns is not destructive on its own, but it feeds
// decisions about what to widen, so a wrong answer here becomes a wrong
// SparseSet later.
func (c *CLIClient) SparseList(workspacePath string) ([]string, error) {
	out, err := c.runInWorkspace(workspacePath, "sparse", "list")
	if err != nil {
		return nil, err
	}
	var patterns []string
	for line := range strings.SplitSeq(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			patterns = append(patterns, line)
		}
	}
	return patterns, nil
}

// WorkspaceForget stops tracking the named workspace's working-copy commit.
// The on-disk directory is not removed.
func (c *CLIClient) WorkspaceForget(repo, name string) error {
	_, err := c.runR(repo, "workspace", "forget", name)
	return err
}

// WorkspaceRoot returns the root directory of the workspace containing
// path. Equivalent to `jj workspace root` invoked from path.
func (c *CLIClient) WorkspaceRoot(path string) (string, error) {
	out, err := c.runIn(path, "workspace", "root")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// UpdateStale brings a stale workspace forward to the current operation
// log head (`jj workspace update-stale`).
func (c *CLIClient) UpdateStale(workspacePath string) error {
	_, err := c.runIn(workspacePath, "workspace", "update-stale")
	return err
}

// MainWorkspaceRoot returns the filesystem root of the main workspace
// containing path. In jj, the main workspace's `.jj/repo` is a directory
// holding the repo storage; secondary workspaces have `.jj/repo` as a file
// containing the relative path to the main workspace's `.jj/repo`.
//
// path may be any directory inside a jj repo or workspace.
func (c *CLIClient) MainWorkspaceRoot(path string) (string, error) {
	root, err := c.WorkspaceRoot(path)
	if err != nil {
		return "", err
	}
	repoPath := filepath.Join(root, ".jj", "repo")
	info, err := os.Stat(repoPath)
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", repoPath, err)
	}
	if info.IsDir() {
		return root, nil
	}
	data, err := os.ReadFile(repoPath)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", repoPath, err)
	}
	target := strings.TrimSpace(string(data))
	if target == "" {
		return "", fmt.Errorf("empty .jj/repo pointer in secondary workspace %s", root)
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, ".jj", target)
	}
	target = filepath.Clean(target)
	if !strings.HasSuffix(target, string(filepath.Separator)+filepath.Join(".jj", "repo")) {
		return "", fmt.Errorf("unexpected .jj/repo target %q", target)
	}
	main := strings.TrimSuffix(target, string(filepath.Separator)+filepath.Join(".jj", "repo"))
	return main, nil
}

// Log returns parsed LogEntry records for revset, ordered by jj's default
// traversal (children before parents). When revset is empty, jj's default
// revset (`revsets.log`) is used.
func (c *CLIClient) Log(repo, revset string) ([]LogEntry, error) {
	args := []string{"log", "--no-graph", "-T", LogEntryTemplate}
	if revset != "" {
		args = append(args, "-r", revset)
	}
	out, err := c.runR(repo, args...)
	if err != nil {
		return nil, err
	}
	return ParseLogEntries([]byte(out))
}

// CurrentChange returns the workspace's `@` change.
func (c *CLIClient) CurrentChange(workspacePath string) (Change, error) {
	out, err := c.runIn(workspacePath, "log", "--no-graph", "-r", "@", "-T", LogEntryTemplate)
	if err != nil {
		return Change{}, err
	}
	entries, err := ParseLogEntries([]byte(out))
	if err != nil {
		return Change{}, err
	}
	if len(entries) == 0 {
		return Change{}, fmt.Errorf("jj log @: no entries returned")
	}
	return entries[0], nil
}

// NearestBookmark returns the closest local bookmark at or below the
// workspace's @ — @ itself when it carries a bookmark, otherwise the nearest
// ancestor that does. Returns "" when no ancestor has a local bookmark.
//
// This is the jj-side equivalent of git's "current branch": jj's working-copy
// commit is normally an empty change on top of the bookmark (the bookmark sits
// on @-), so inspecting @ alone misses it.
//
// The revset `heads(::@ & bookmarks())` selects, among @ and its ancestors that
// carry a local bookmark, the one(s) nearest @. Must run inside the workspace
// directory (like CurrentChange) so @ resolves to this workspace and not the
// repo's default workspace.
func (c *CLIClient) NearestBookmark(workspacePath string) (string, error) {
	out, err := c.runIn(workspacePath, "log", "--no-graph", "-r", "heads(::@ & bookmarks())", "-T", LogEntryTemplate)
	if err != nil {
		return "", err
	}
	entries, err := ParseLogEntries([]byte(out))
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if len(e.Bookmarks) > 0 {
			return e.Bookmarks[0], nil
		}
	}
	return "", nil
}

// Resolve resolves revset to a single commit id. Errors if revset is empty
// or resolves to multiple commits.
func (c *CLIClient) Resolve(repo, revset string) (string, error) {
	if revset == "" {
		return "", fmt.Errorf("jj resolve: empty revset")
	}
	out, err := c.runR(repo, "log", "--no-graph", "-r", revset, "-T", `commit_id.short(40) ++ "\n"`, "-n", "1")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(out)
	if id == "" {
		return "", fmt.Errorf("jj resolve %q: no matching commit", revset)
	}
	return id, nil
}

// Status returns a parsed snapshot of the workspace state. The current
// change is fetched in the same invocation chain so callers don't have to
// run two commands.
func (c *CLIClient) Status(workspacePath string) (Status, error) {
	out, err := c.runIn(workspacePath, "status")
	if err != nil {
		return Status{}, err
	}
	st := parseStatus(out)
	cur, err := c.CurrentChange(workspacePath)
	if err == nil {
		st.CurrentChange = cur
	}
	return st, nil
}

// IsClean reports whether the working copy matches its parent commit. When
// dirty, the second return is the list of porcelain-style entries so the
// caller can display them.
func (c *CLIClient) IsClean(workspacePath string) (bool, []string, error) {
	out, err := c.runIn(workspacePath, "status")
	if err != nil {
		return false, nil, err
	}
	st := parseStatus(out)
	if st.Clean {
		return true, nil, nil
	}
	var entries []string
	for _, f := range st.Added {
		entries = append(entries, "A "+f)
	}
	for _, f := range st.Modified {
		entries = append(entries, "M "+f)
	}
	for _, f := range st.Deleted {
		entries = append(entries, "D "+f)
	}
	return false, entries, nil
}

// parseStatus translates `jj status` plain-text output into a Status.
// jj status surfaces a block of "Working copy changes:" lines of the form
// "<flag> <path>" where flag is one of A/M/D, and an "Untracked paths:" block
// of "? <path>" lines. A "The working copy has no changes." string indicates
// a clean copy.
func parseStatus(out string) Status {
	st := Status{Clean: true}
	inChanges, inUntracked := false, false
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimRight(raw, "\r")
		switch {
		case strings.HasPrefix(line, "Working copy changes:"):
			inChanges, inUntracked = true, false
			st.Clean = false
			continue
		case strings.HasPrefix(line, "Untracked paths:"):
			inChanges, inUntracked = false, true
			continue
		case strings.HasPrefix(line, "Working copy "), strings.HasPrefix(line, "Parent commit "):
			inChanges, inUntracked = false, false
			continue
		case strings.HasPrefix(line, "The working copy has no changes."):
			st.Clean = true
			inChanges = false
			continue
		}
		if inUntracked {
			if path, ok := strings.CutPrefix(strings.TrimSpace(line), "? "); ok {
				st.Untracked = append(st.Untracked, strings.TrimSpace(path))
			}
			continue
		}
		if !inChanges {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if len(trimmed) < 2 || trimmed[1] != ' ' {
			continue
		}
		flag := trimmed[0]
		path := strings.TrimSpace(trimmed[2:])
		switch flag {
		case 'A':
			st.Added = append(st.Added, path)
		case 'M':
			st.Modified = append(st.Modified, path)
		case 'D':
			st.Deleted = append(st.Deleted, path)
		}
	}
	return st
}

// AheadBehind reports how many commits the local bookmark is ahead of and
// behind its `origin` remote counterpart. Matches the git client's behaviour:
// when either the local or remote bookmark is missing, both counts are zero
// and err is nil (a missing remote is not a meaningful "ahead by N"
// statement, since there is nothing to be ahead *of*).
func (c *CLIClient) AheadBehind(repo, bookmark string) (ahead, behind int, err error) {
	if bookmark == "" {
		return 0, 0, fmt.Errorf("jj AheadBehind: empty bookmark name")
	}
	hasLocal, hasRemote, err := c.bookmarkPairExists(repo, bookmark, "origin")
	if err != nil {
		return 0, 0, err
	}
	if !hasLocal || !hasRemote {
		return 0, 0, nil
	}
	ahead, err = c.countRevset(repo, fmt.Sprintf(
		"remote_bookmarks(exact:%q, remote=exact:%q)..bookmarks(exact:%q)",
		bookmark, "origin", bookmark,
	))
	if err != nil {
		return 0, 0, err
	}
	behind, err = c.countRevset(repo, fmt.Sprintf(
		"bookmarks(exact:%q)..remote_bookmarks(exact:%q, remote=exact:%q)",
		bookmark, bookmark, "origin",
	))
	if err != nil {
		return 0, 0, err
	}
	return ahead, behind, nil
}

// bookmarkPairExists reports whether the bookmark exists locally and on
// the named remote. Used to short-circuit AheadBehind when there is no
// meaningful comparison to make.
func (c *CLIClient) bookmarkPairExists(repo, bookmark, remote string) (local, hasRemote bool, err error) {
	all, err := c.BookmarkList(repo, BookmarkListOpts{AllRemotes: true, Names: []string{bookmark}})
	if err != nil {
		return false, false, err
	}
	for _, b := range all {
		if b.Name != bookmark {
			continue
		}
		switch b.Remote {
		case "":
			local = true
		case remote:
			hasRemote = true
		}
	}
	return local, hasRemote, nil
}

// CountRevset returns the number of commits matching revset, suitable for
// ancestry and containment checks. Callers compose their own revset string
// rather than picking from a fixed menu of helpers.
//
// Examples:
//
//	count "(A)..(B)"          → commits in B not in A
//	count "(X) & ::(Y)"       → 1 if X is an ancestor of Y, else 0
//
// An empty result returns 0 with no error.
func (c *CLIClient) CountRevset(repo, revset string) (int, error) {
	return c.countRevset(repo, revset)
}

// countRevset returns the number of commits matching revset. An empty
// revset result returns 0 with no error.
func (c *CLIClient) countRevset(repo, revset string) (int, error) {
	out, err := c.runR(repo, "log", "--no-graph", "-T", `"x\n"`, "-r", revset)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n, nil
}

// DiffStat returns the total number of added and deleted lines across the
// diff between revset and its parent. revset must resolve to a single
// commit (typical values: "@", "@-", a change id, a bookmark).
func (c *CLIClient) DiffStat(repo, revset string) (added, deleted int, err error) {
	if revset == "" {
		return 0, 0, fmt.Errorf("jj DiffStat: empty revset")
	}
	out, err := c.runR(repo, "diff", "-r", revset, "--stat")
	if err != nil {
		return 0, 0, err
	}
	return parseDiffStatSummary(out)
}

// parseDiffStatSummary extracts insertion / deletion counts from the
// trailing summary line of `jj diff --stat`, which is shaped like:
//
//	N files changed, X insertions(+), Y deletions(-)
//
// One side may be absent ("X insertions(+)" only, or "Y deletions(-)"
// only). An empty diff yields (0, 0, nil).
func parseDiffStatSummary(out string) (added, deleted int, err error) {
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if !strings.Contains(line, "insertion") && !strings.Contains(line, "deletion") {
			continue
		}
		for _, part := range strings.Split(line, ",") {
			part = strings.TrimSpace(part)
			fields := strings.Fields(part)
			if len(fields) < 2 {
				continue
			}
			n, convErr := strconv.Atoi(fields[0])
			if convErr != nil {
				continue
			}
			switch {
			case strings.HasPrefix(fields[1], "insertion"):
				added = n
			case strings.HasPrefix(fields[1], "deletion"):
				deleted = n
			}
		}
	}
	return added, deleted, nil
}

// DiffSummary returns the categorised per-file changes for revset (added,
// modified, deleted), parsed from `jj diff --summary`. Used by callers
// that need to distinguish file creation from modification (e.g. pilot's
// "specs created" metric).
//
// Paths are repo-relative. revset must resolve to a single commit.
func (c *CLIClient) DiffSummary(repo, revset string) ([]FileChange, error) {
	if revset == "" {
		return nil, fmt.Errorf("jj DiffSummary: empty revset")
	}
	out, err := c.runIn(repo, "diff", "-r", revset, "--summary")
	if err != nil {
		return nil, err
	}
	var changes []FileChange
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) < 3 || line[1] != ' ' {
			continue
		}
		status := rune(line[0])
		if status != 'A' && status != 'M' && status != 'D' {
			continue
		}
		path := strings.TrimSpace(line[2:])
		if path == "" {
			continue
		}
		changes = append(changes, FileChange{Status: status, Path: path})
	}
	return changes, nil
}

// ChangedFiles returns the file paths touched by the diff of revset against
// its parent, sourced from `jj diff --name-only`. revset must resolve to a
// single commit. An empty diff yields an empty slice with no error.
//
// Paths are returned relative to the repo root. We achieve this by running
// jj from inside repo (jj diff --name-only emits paths relative to cwd).
func (c *CLIClient) ChangedFiles(repo, revset string) ([]string, error) {
	if revset == "" {
		return nil, fmt.Errorf("jj ChangedFiles: empty revset")
	}
	out, err := c.runIn(repo, "diff", "-r", revset, "--name-only")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.TrimSpace(line)
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

// BookmarkList lists bookmarks matching the filters in opts.
func (c *CLIClient) BookmarkList(repo string, opts BookmarkListOpts) ([]Bookmark, error) {
	args := []string{"bookmark", "list", "-T", BookmarkListTemplate}
	if opts.AllRemotes {
		args = append(args, "--all-remotes")
	}
	if opts.Tracked {
		args = append(args, "--tracked")
	}
	if opts.Conflicted {
		args = append(args, "--conflicted")
	}
	if opts.Remote != "" {
		args = append(args, "--remote", opts.Remote)
	}
	args = append(args, opts.Names...)
	out, err := c.runR(repo, args...)
	if err != nil {
		return nil, err
	}
	all, err := ParseBookmarks([]byte(out))
	if err != nil {
		return nil, err
	}
	if !opts.Local {
		return all, nil
	}
	filtered := all[:0]
	for _, b := range all {
		if b.Remote == "" {
			filtered = append(filtered, b)
		}
	}
	return filtered, nil
}

// BookmarkSet creates or moves a bookmark to revset. allowBackwards
// passes --allow-backwards so moving the bookmark to an ancestor or sibling
// succeeds on jj < 0.48 (jj >= 0.48 allows backward moves by default and
// treats --allow-backwards as a no-op).
func (c *CLIClient) BookmarkSet(repo, name, revset string, allowBackwards bool) error {
	args := []string{"bookmark", "set"}
	if allowBackwards {
		args = append(args, "--allow-backwards")
	}
	if revset != "" {
		args = append(args, "-r", revset)
	}
	args = append(args, name)
	_, err := c.runR(repo, args...)
	return err
}

// BookmarkCreate creates a bookmark at revset. Errors if it already exists
// (use BookmarkSet to move an existing bookmark).
func (c *CLIClient) BookmarkCreate(repo, name, revset string) error {
	args := []string{"bookmark", "create"}
	if revset != "" {
		args = append(args, "-r", revset)
	}
	args = append(args, name)
	_, err := c.runR(repo, args...)
	return err
}

// BookmarkTrack starts tracking name@remote, creating (or associating) a
// local bookmark named `name` that follows the remote. A tracked bookmark
// drops out of the default immutable set, so its commits become mutable and
// `jj git push` will update the remote branch. Re-tracking an already-tracked
// bookmark is treated as success.
//
// jj treats "already tracked" as a no-op (exit 0, just a warning) even when
// the local bookmark was since deleted — e.g. by a prior workspace cleanup —
// while the remote's tracking metadata persisted. That leaves `name`
// unresolvable even though tracking "succeeded", so verify the local
// bookmark actually exists afterward and repair it by pointing it at the
// remote's current target if not.
func (c *CLIClient) BookmarkTrack(repo, name, remote string) error {
	_, err := c.runR(repo, "bookmark", "track", name+"@"+remote)
	if err != nil && !strings.Contains(err.Error(), "already tracked") {
		return err
	}
	bms, lerr := c.BookmarkList(repo, BookmarkListOpts{AllRemotes: true, Names: []string{name}})
	if lerr != nil {
		return lerr
	}
	for _, b := range bms {
		if b.Name == name && b.Remote == "" && b.Present {
			return nil
		}
	}
	_, err = c.runR(repo, "bookmark", "set", name, "-r", name+"@"+remote)
	return err
}

// BookmarkDelete deletes a bookmark and queues the deletion to be pushed
// to any tracked remote on the next `jj git push`.
func (c *CLIClient) BookmarkDelete(repo, name string) error {
	_, err := c.runR(repo, "bookmark", "delete", name)
	return err
}

// New creates a new change. revset, when non-empty, becomes the new
// change's parent (default @). msg, when non-empty, populates the
// description without invoking an editor.
func (c *CLIClient) New(workspacePath, revset, msg string) error {
	args := []string{"new"}
	if msg != "" {
		args = append(args, "-m", msg)
	}
	if revset != "" {
		args = append(args, revset)
	}
	_, err := c.runIn(workspacePath, args...)
	return err
}

// Describe sets the description on the workspace's current change without
// invoking an editor.
func (c *CLIClient) Describe(workspacePath, msg string) error {
	_, err := c.runIn(workspacePath, "describe", "-m", msg)
	return err
}

// EditChange moves the workspace's @ to revset (`jj edit`). Use sparingly;
// jj's docs steer callers towards `jj new`.
func (c *CLIClient) EditChange(workspacePath, revset string) error {
	if revset == "" {
		return fmt.Errorf("jj edit: empty revset")
	}
	_, err := c.runIn(workspacePath, "edit", revset)
	return err
}

// Restore restores paths in the working copy at workspacePath from its parent
// (@-), discarding the working copy's changes to those paths (`jj restore`).
// Paths are interpreted relative to workspacePath. With no paths, jj restores
// the entire working copy — callers that mean "only these files" must pass an
// explicit, non-empty list.
func (c *CLIClient) Restore(workspacePath string, paths []string) error {
	args := append([]string{"restore"}, paths...)
	_, err := c.runIn(workspacePath, args...)
	return err
}

// GitInit runs `jj git init --colocate` at path, so the resulting repo has
// a real .git dir alongside .jj and both jj and git commands work in it.
// When opts.GitRepo is set, --git-repo is forwarded instead (mutually
// exclusive with --colocate; it disables colocation for that case).
func (c *CLIClient) GitInit(path string, opts InitOpts) error {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return fmt.Errorf("jj git init: mkdir %s: %w", path, err)
	}
	args := []string{"git", "init"}
	if opts.GitRepo != "" {
		args = append(args, "--git-repo", opts.GitRepo)
	} else {
		args = append(args, "--colocate")
	}
	_, err := c.runIn(path, args...)
	if err != nil {
		return err
	}
	if opts.RemoteName != "" && opts.RemoteName != "origin" && opts.GitRepo != "" {
		// jj does not expose a remote rename during init; if a custom
		// remote name was requested, rename after the fact.
		_, err = c.runIn(path, "git", "remote", "rename", "origin", opts.RemoteName)
		if err != nil {
			return err
		}
	}
	return nil
}

// GitClone clones url into dest using `jj git clone --colocate`, so the
// clone has a real .git dir alongside .jj. The destination directory is
// created if missing.
func (c *CLIClient) GitClone(url, dest string) error {
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("jj git clone: mkdir parent %s: %w", parent, err)
	}
	_, err := c.runIn(parent, "git", "clone", "--colocate", url, dest)
	return err
}

// GitRemoteAdd registers a new git remote with the repo.
func (c *CLIClient) GitRemoteAdd(repo, name, url string) error {
	_, err := c.runR(repo, "git", "remote", "add", name, url)
	return err
}

// GitRemoteRemove removes a git remote from the repo. Safe to call on a
// remote that doesn't exist (returns jj's "no such remote" error verbatim).
func (c *CLIClient) GitRemoteRemove(repo, name string) error {
	_, err := c.runR(repo, "git", "remote", "remove", name)
	return err
}

// GitFetch runs `jj git fetch [--remote R] [--branch X...]`.
func (c *CLIClient) GitFetch(repo, remote string, refs []string) error {
	args := []string{"git", "fetch"}
	if remote != "" {
		args = append(args, "--remote", remote)
	}
	for _, r := range refs {
		args = append(args, "--branch", r)
	}
	_, err := c.runR(repo, args...)
	return err
}

// GitFetchTags fetches tags matching patterns (`jj git fetch --tag`), or all
// tags when patterns is empty.
//
// This is separate from GitFetch because the two are mutually exclusive in
// practice: `jj git fetch --branch X` restricts the fetch to bookmarks, so a
// repo cloned or updated that way has no tags locally — and tags are precisely
// what pins a Go module version to a commit.
//
// Patterns use jj's glob syntax, where only `*` is expanded.
func (c *CLIClient) GitFetchTags(repo, remote string, patterns []string) error {
	args := []string{"git", "fetch"}
	if remote != "" {
		args = append(args, "--remote", remote)
	}
	if len(patterns) == 0 {
		patterns = []string{"glob:*"}
	}
	for _, p := range patterns {
		args = append(args, "--tag", p)
	}
	_, err := c.runR(repo, args...)
	return err
}

// GitPush pushes per opts. Recognised stderr patterns are translated into
// the package-level typed errors ErrLeaseFailed and ErrNothingToPush so
// callers can distinguish lease conflicts from no-op pushes without
// string-matching themselves.
//
// jj implicitly accepts new bookmarks when they are named via --bookmark, and
// jj 0.45 removed the --allow-new flag outright. opts.AllowNew is therefore
// retained on the struct (for API stability across jj versions) but is
// deliberately not translated to a CLI flag here.
func (c *CLIClient) GitPush(repo string, opts PushOpts) (PushResult, error) {
	args := []string{"git", "push"}
	if opts.Remote != "" {
		args = append(args, "--remote", opts.Remote)
	}
	for _, b := range opts.Bookmarks {
		args = append(args, "--bookmark", b)
	}
	if len(opts.Bookmarks) == 0 {
		args = append(args, "--tracked")
	}
	if opts.AllowEmptyDescription {
		args = append(args, "--allow-empty-description")
	}
	if opts.DryRun {
		args = append(args, "--dry-run")
	}

	full := append([]string{"-R", repo}, args...)
	cmd := c.command("", full...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()

	combined := stderr.String() + stdout.String()
	if err != nil {
		if ctxErr := c.ctxErr(); ctxErr != nil {
			return PushResult{}, fmt.Errorf("jj %s: %w", strings.Join(full, " "), ctxErr)
		}
		if isLeaseFailure(combined) {
			return PushResult{}, fmt.Errorf("%w: %s", ErrLeaseFailed, strings.TrimSpace(combined))
		}
		if isNothingToPush(combined) {
			return PushResult{}, ErrNothingToPush
		}
		return PushResult{}, fmt.Errorf("jj %s: %s: %w",
			strings.Join(full, " "), strings.TrimSpace(combined), err)
	}
	// jj 0.42 exits 0 even when there is nothing to push. Treat the
	// "Nothing changed." / "No bookmarks to push." messages as
	// ErrNothingToPush so callers don't have to special-case a successful
	// no-op.
	if isNothingToPush(combined) {
		return PushResult{}, ErrNothingToPush
	}
	return PushResult{Pushed: append([]string(nil), opts.Bookmarks...)}, nil
}

// isLeaseFailure matches jj's safety-check refusal text. jj 0.42 prints
// "Refusing to push a bookmark that unexpectedly moved on the remote." or
// the older "remote bookmark moved unexpectedly" depending on version.
func isLeaseFailure(s string) bool {
	low := strings.ToLower(s)
	return strings.Contains(low, "remote bookmark moved unexpectedly") ||
		strings.Contains(low, "unexpectedly moved on the remote") ||
		strings.Contains(low, "refusing to push")
}

// isNothingToPush matches jj's no-op-push messages.
func isNothingToPush(s string) bool {
	low := strings.ToLower(s)
	return strings.Contains(low, "no bookmarks to push") ||
		strings.Contains(low, "nothing changed")
}
