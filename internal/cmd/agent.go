package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/proc"
	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/dmihalcik-virtru/wgo/models"
	"github.com/spf13/cobra"
)

const (
	// heartbeatThrottle bounds how often a heartbeat (the statusline's
	// env-detected one, or a hook's PostToolUse) rewrites state.json: a
	// session touched within this window with nothing new to record is left
	// alone.
	heartbeatThrottle = 60 * time.Second
	// agentStaleAfter is the quiet window. A session with activity inside it
	// is active. Past it, an inferred session is removed whatever its
	// process. Otherwise a session with a verified live process stays live, one
	// whose recorded process exited is removed, and any other session (no
	// process identity, or one that cannot be checked) becomes uncertain.
	agentStaleAfter = 10 * time.Minute
	// agentMaxAge bounds how long a session without a verifiable process is
	// kept after its last activity, so abandoned sessions cannot accumulate.
	agentMaxAge = 24 * time.Hour
	// daemonConversationMaxAge caps hook conversations while a shared app or
	// service stays open: its process does not identify one conversation.
	daemonConversationMaxAge = time.Hour
	// agentAncestorDepth bounds the walk up the process tree when looking for
	// the agent process behind a hook or `agent start`.
	agentAncestorDepth = 16
)

// Seams for tests: the clock, the process table and the starting point of
// the ancestor walk.
var (
	agentNow                      = time.Now
	procInspector  proc.Inspector = proc.System()
	agentParentPID                = os.Getppid
)

func agentPolicy() store.AgentPolicy {
	return store.AgentPolicy{Window: agentStaleAfter, MaxAge: agentMaxAge, DaemonConversationMaxAge: daemonConversationMaxAge, Procs: procInspector}
}

// Flag values, one set per subcommand so their defaults never interfere.
var (
	startOpts        agentStartOpts
	heartbeatSession string
	heartbeatStatus  string
	stopSession      string
	agentStatusJSON  bool
)

// agentCmd is the parent for agent-session tracking.
var agentCmd = &cobra.Command{
	Use:   "agent",
	Short: "Track which AI agent is working in which workspace",
	Long: `Record and inspect AI agent sessions across workspaces.

Each session has its own ID, so several agents can share a workspace or an
effort. Sessions come from three places:

  wgo agent start      an explicit session, for any tool or script
  wgo agent hook       Claude Code, Codex, Antigravity, or OpenCode hooks (see contrib/)
  wgo . / statusline   inside Claude Code, Antigravity, or OpenCode, a
                       heartbeat that refreshes its
                       agent's session in the workspace, or keeps a single
                       inferred one when that agent has none

Liveness: a session with activity in the last 10 minutes is active. After that,
an inferred session is removed, whatever its process. Otherwise a session whose
agent process is verified alive (PID and start time match) stays live however
quiet it is; a session whose recorded process has exited is removed; any other
session (no recorded process, or one wgo cannot check) is shown as uncertain
and removed after 24 hours or by "wgo agent stop". Antigravity and OpenCode
hook conversations become uncertain after 10 minutes and expire after 1 hour
without a hook event, even while the app or daemon remains open.`,
	RunE: func(_ *cobra.Command, _ []string) error {
		return runAgentStatus(os.Stdout, false)
	},
}

var agentStartCmd = &cobra.Command{
	Use:   "start [tool]",
	Short: "Record an agent session for the current workspace",
	Long: `Record an agent session for the current workspace.

The tool (claude, codex, cursor, ...) defaults to the detected agent when wgo
runs inside one. Without --session an ID such as "claude-3f9a2c" is generated.

Scripts should pass --json and read the "id" field rather than parse the
human-readable line:

  id=$(wgo agent start codex --json | jq -r .id)
  ...
  wgo agent stop --session "$id"

wgo looks up the tool's process by walking up from its parent process, and
records its PID and start time so a quiet but running agent is never expired.
Use --pid when the tool reports its own PID.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(_ *cobra.Command, args []string) error {
		o := startOpts
		if len(args) == 1 {
			o.Tool = args[0]
		}
		return runAgentStart(os.Stdout, o)
	},
}

var agentHeartbeatCmd = &cobra.Command{
	Use:   "heartbeat",
	Short: "Refresh an agent session and optionally set its status",
	Long: `Refresh an agent session's last activity, and optionally its status.

--session may be omitted only when exactly one session exists in the current
workspace.`,
	Args: cobra.NoArgs,
	RunE: func(_ *cobra.Command, _ []string) error {
		return runAgentHeartbeat(os.Stdout, heartbeatSession, heartbeatStatus)
	},
}

var agentStopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Clear an agent session",
	Long: `Clear an agent session.

--session may be omitted only when exactly one session exists in the current
workspace; otherwise the candidates are listed.`,
	Args: cobra.NoArgs,
	RunE: func(_ *cobra.Command, _ []string) error {
		return runAgentStop(os.Stdout, stopSession)
	},
}

var agentStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show agent sessions across workspaces",
	Args:  cobra.NoArgs,
	RunE: func(_ *cobra.Command, _ []string) error {
		return runAgentStatus(os.Stdout, agentStatusJSON)
	},
}

func init() {
	rootCmd.AddCommand(agentCmd)
	agentCmd.AddCommand(agentStartCmd, agentHeartbeatCmd, agentStopCmd, agentStatusCmd)

	agentStartCmd.Flags().StringVar(&startOpts.Session, "session", "", "session ID (default: generated, e.g. claude-3f9a2c)")
	agentStartCmd.Flags().StringVar(&startOpts.Theme, "theme", "", "effort or theme this session works on")
	agentStartCmd.Flags().StringVar(&startOpts.Status, "status", string(store.AgentWorking), "initial status: working, waiting or idle")
	agentStartCmd.Flags().IntVar(&startOpts.PID, "pid", 0, "PID of the agent process, when the tool provides it")
	agentStartCmd.Flags().BoolVar(&startOpts.JSON, "json", false, "print the session as JSON (machine-readable; includes the id)")

	agentHeartbeatCmd.Flags().StringVar(&heartbeatSession, "session", "", "session ID")
	agentHeartbeatCmd.Flags().StringVar(&heartbeatStatus, "status", "", "new status: working, waiting or idle")

	agentStopCmd.Flags().StringVar(&stopSession, "session", "", "session ID")

	agentStatusCmd.Flags().BoolVar(&agentStatusJSON, "json", false, "print sessions as JSON")
}

// workspaceRoot resolves the current workspace root, matching the key
// buildContextOpts uses when populating ctx.Agent. A variable so tests can
// run the commands without a jj workspace.
var workspaceRoot = func() (string, error) {
	cwd, err := resolveCwd()
	if err != nil {
		return "", err
	}
	return workspaceRootOf(cwd)
}

// errNotJJRepo reports a directory outside any jj workspace. It is checked on
// the filesystem, so unlike other workspace lookup errors it does not mean
// that jj itself failed.
var errNotJJRepo = errors.New("not a jj repository")

func workspaceRootOf(dir string) (string, error) {
	return workspaceRootWith(jj.NewCLI(), dir)
}

func workspaceRootWith(jjc *jj.CLIClient, dir string) (string, error) {
	if !jjc.IsRepo(dir) {
		return "", errNotJJRepo
	}
	wsRoot, err := jjc.Root(dir)
	if err != nil {
		return "", fmt.Errorf("failed to get workspace root: %w", err)
	}
	return wsRoot, nil
}

// workspaceInfo is what a new session records about where it runs.
type workspaceInfo struct {
	Root, Repo, Branch string
	// BranchKnown is false when the bookmark lookup failed, so Branch ""
	// does not mean "no bookmark".
	BranchKnown bool
}

// workspaceLookupTimeout is the budget the jj calls in lookupWorkspace share.
// Its callers are Claude Code hooks and `wgo agent start`, which non-hook
// tools call the same way. A hook holds up the user's prompt
// (UserPromptSubmit) or turn end (Stop) until it exits or Claude Code kills
// it, 10s in contrib/claude-code-hooks.md, and jj can take far longer than
// that on a large or busy repo. The worst case is this 2s, plus up to jj's
// interruptGrace (5s) for the interrupted jj to exit, plus hookLockTimeout
// (2s): about 9s, leaving under 1s for everything else. Raising any of them
// means raising the documented hook timeout too.
var workspaceLookupTimeout = 2 * time.Second

// lookupWorkspace resolves the workspace root, its repository's main root and
// the nearest bookmark at or below @ for dir. A dir that is not in a
// workspace but holds several resolves to itself, with no repository or
// bookmark. These are jj subprocess calls,
// so hooks make them only when creating a session or on the events that
// refresh one (SessionStart, UserPromptSubmit, Stop), never on PostToolUse.
// They run with --ignore-working-copy, so recording a session never
// snapshots the working copy, which would take jj's working-copy lock and
// race the agent's own jj commands. Together they give up after
// workspaceLookupTimeout (an interrupted jj may take up to interruptGrace
// more to exit), returning an error that wraps context.DeadlineExceeded.
var lookupWorkspace = func(dir string) (workspaceInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), workspaceLookupTimeout)
	defer cancel()
	jjc := jj.NewCLI().ReadOnly().WithContext(ctx)
	wsRoot, err := workspaceRootWith(jjc, dir)
	if errors.Is(err, errNotJJRepo) {
		if abs, absErr := filepath.Abs(dir); absErr == nil && len(groupWorkspaces(abs)) > 0 {
			// A folder of workspaces (see groupWorkspaces) is where the
			// session runs. It has no repository or bookmark of its own, so
			// none is recorded: BranchKnown false keeps what an edit in one
			// of its workspaces recorded.
			return workspaceInfo{Root: abs}, nil
		}
	}
	if err != nil {
		return workspaceInfo{}, err
	}
	repo, err := jjc.MainWorkspaceRoot(wsRoot)
	if err != nil {
		debugf("agent: main workspace root for %s: %v; using the workspace itself, so conflicts with other workspaces of this repo go undetected", wsRoot, err)
		repo = wsRoot
	}
	branch, known := bookmarkOf(jjc, wsRoot)
	if err := ctx.Err(); err != nil {
		// The fallbacks above would record the workspace as its own repo
		// and its bookmark as unknown; a slow jj is not evidence of either.
		return workspaceInfo{}, fmt.Errorf("jj did not answer within %s: %w", workspaceLookupTimeout, err)
	}
	return workspaceInfo{Root: wsRoot, Repo: repo, Branch: branch, BranchKnown: known}, nil
}

// bookmarkOf returns the workspace's nearest bookmark ("" for none). ok is
// false when the lookup failed (jj busy, say), so callers keep what they
// recorded instead of treating the failure as "no bookmark".
func bookmarkOf(jjc jj.Client, workspacePath string) (bookmark string, ok bool) {
	bm, err := jjc.NearestBookmark(workspacePath)
	if err != nil {
		debugf("agent: bookmark for %s: %v", workspacePath, err)
		return "", false
	}
	return bm, true
}

var currentWorkspace = func() (workspaceInfo, error) {
	cwd, err := resolveCwd()
	if err != nil {
		return workspaceInfo{}, err
	}
	return lookupWorkspace(cwd)
}

// agentProcess finds the agent's own process: the given PID when the tool
// provides one, otherwise the nearest ancestor whose name (or, for script
// runtimes, arguments) matches the tool. It returns zeros when there is no
// reliable identity, which leaves liveness to the quiet-time rules.
func agentProcess(tool string, pid int) (int, int64) {
	if pid > 0 {
		info, err := procInspector.Lookup(pid)
		if err != nil {
			debugf("agent: --pid %d: %v", pid, err)
			return 0, 0
		}
		return info.PID, info.Start
	}
	info, ok, err := proc.FindAncestor(procInspector, agentParentPID(), agentAncestorDepth, func(i proc.Info) bool {
		return proc.MatchesTool(procInspector, i, tool)
	})
	if err != nil {
		debugf("agent: process walk for %s failed (%v); recording no process identity", tool, err)
		return 0, 0
	}
	if !ok {
		debugf("agent: no %s process among ancestors; recording no process identity", tool)
		return 0, 0
	}
	return info.PID, info.Start
}

type agentStartOpts struct {
	Tool, Session, Theme, Status string
	PID                          int
	JSON                         bool
}

func runAgentStart(w io.Writer, o agentStartOpts) error {
	tool := store.NormalizeAgentTool(o.Tool)
	if tool == "" {
		tool = detectAgent()
	}
	if tool == "" {
		return fmt.Errorf("agent name must not be empty: name the tool, e.g. wgo agent start claude")
	}
	if o.Session != "" && !store.ValidAgentSessionID(o.Session) {
		return fmt.Errorf("invalid --session %q: use letters, digits, '.', '_', ':' or '-' (max 128)", o.Session)
	}
	status := store.AgentWorking
	if o.Status != "" {
		st, err := store.ParseAgentStatus(o.Status)
		if err != nil {
			return err
		}
		status = st
	}
	ws, err := currentWorkspace()
	if err != nil {
		return err
	}
	pid, start := agentProcess(tool, o.PID)

	s, err := store.New()
	if err != nil {
		return err
	}
	var saved store.AgentSession
	var conflicts []string
	err = s.MutateState(func(state *store.State) (bool, error) {
		now := agentNow()
		state.PruneAgentSessions(now, agentPolicy())
		id := o.Session
		for id == "" || (o.Session == "" && state.GetAgentSession(id) != nil) {
			id = store.NewAgentSessionID(tool)
		}
		sess, err := state.UpsertAgentSession(store.AgentSession{
			ID: id, Tool: tool, ThemeID: o.Theme, Status: status, Source: store.SourceExplicit,
			WorktreePath: ws.Root, RepoPath: ws.Repo, Branch: ws.Branch,
			PID: pid, ProcStart: start,
		}, now)
		if err != nil {
			return false, err
		}
		dropInferredDuplicate(state, tool, ws.Root, sess.PID, sess.ProcStart)
		saved = sess
		conflicts = store.AgentConflicts(state.ObserveAgentSessions(now, agentPolicy()))[sess.ID]
		return true, nil
	})
	if err != nil {
		return err
	}
	if o.JSON {
		return writeJSON(w, sessionJSON(store.ObservedSession{AgentSession: saved, Liveness: store.LivenessActive}, conflicts))
	}
	fmt.Fprintf(w, "🤖 %s %s in %s\n", saved.Tool, saved.Status, saved.WorktreePath)
	fmt.Fprintf(w, "   session %s (stop with: wgo agent stop --session %s)\n", saved.ID, saved.ID)
	if len(conflicts) > 0 {
		fmt.Fprintf(w, "   ⚠ possible conflict: %s also active on %s\n", strings.Join(conflicts, ", "), saved.Branch)
	}
	return nil
}

// dropInferredDuplicate removes the statusline's inferred session for a tool
// and workspace once the agent whose process is pid/start has a managed
// session there, so that agent is not listed twice. An inferred session that
// records a different running agent (another claude without hooks, say) is
// that agent's only session and is kept; removing it would have the two
// agents delete and recreate it on every render. A session that only has the
// inferred ID, because `agent start --session` adopted it, is not inferred
// and is kept.
func dropInferredDuplicate(state *store.State, tool, wsRoot string, pid int, start int64) bool {
	id := store.InferredAgentSessionID(tool, wsRoot)
	sess := state.GetAgentSession(id)
	if sess == nil || sess.Source != store.SourceInferred || recordsOtherAgent(*sess, pid, start) {
		return false
	}
	return state.RemoveAgentSession(id)
}

// recordsOtherAgent reports whether sess records a running process other
// than the agent process pid/start. When that agent's process is unknown
// (pid 0), no session is known to be another's.
func recordsOtherAgent(sess store.AgentSession, pid int, start int64) bool {
	return pid != 0 && proc.Check(procInspector, sess.PID, sess.ProcStart) == proc.Running &&
		(sess.PID != pid || sess.ProcStart != start)
}

// selectSession resolves an explicit or implied session ID. An omitted ID is
// accepted only when exactly one session exists in the current workspace.
// found is false when an explicit ID names no session.
func selectSession(state *store.State, id string, wsRoot func() (string, error)) (sess store.AgentSession, found bool, err error) {
	if id != "" {
		if got := state.GetAgentSession(id); got != nil {
			return *got, true, nil
		}
		return store.AgentSession{}, false, nil
	}
	root, err := wsRoot()
	if err != nil {
		return store.AgentSession{}, false, fmt.Errorf("%w; pass --session to name the session", err)
	}
	candidates := state.AgentSessionsIn(root)
	switch len(candidates) {
	case 0:
		return store.AgentSession{}, false, nil
	case 1:
		return candidates[0], true, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d agent sessions in %s; choose one with --session:", len(candidates), root)
	for _, c := range candidates {
		fmt.Fprintf(&b, "\n  %s  %s %s, since %s", c.ID, c.Tool, c.Status, formatTime(c.StartTime))
	}
	return store.AgentSession{}, false, fmt.Errorf("%s", b.String())
}

func runAgentHeartbeat(w io.Writer, id, status string) error {
	var st store.AgentStatus
	if status != "" {
		parsed, err := store.ParseAgentStatus(status)
		if err != nil {
			return err
		}
		st = parsed
	}
	if id != "" && !store.ValidAgentSessionID(id) {
		return fmt.Errorf("invalid --session %q", id)
	}
	s, err := store.New()
	if err != nil {
		return err
	}
	var saved store.AgentSession
	err = s.MutateState(func(state *store.State) (bool, error) {
		sess, found, err := selectSession(state, id, workspaceRoot)
		if err != nil {
			return false, err
		}
		if !found {
			if id == "" {
				return false, fmt.Errorf("no agent session in this workspace; start one with: wgo agent start <tool>")
			}
			return false, fmt.Errorf("no agent session %s; start one with: wgo agent start --session %s <tool>", id, id)
		}
		now := agentNow()
		sess.Status = st
		saved, err = state.UpsertAgentSession(sess, now)
		if err != nil {
			return false, err
		}
		state.PruneAgentSessions(now, agentPolicy())
		return true, nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "🤖 %s %s (session %s)\n", saved.Tool, saved.Status, saved.ID)
	return nil
}

func runAgentStop(w io.Writer, id string) error {
	if id != "" && !store.ValidAgentSessionID(id) {
		return fmt.Errorf("invalid --session %q", id)
	}
	s, err := store.New()
	if err != nil {
		return err
	}
	var removed store.AgentSession
	found := false
	where := id
	err = s.MutateState(func(state *store.State) (bool, error) {
		sess, ok, err := selectSession(state, id, func() (string, error) {
			root, err := workspaceRoot()
			where = root
			return root, err
		})
		if err != nil || !ok {
			return false, err
		}
		removed, found = sess, state.RemoveAgentSession(sess.ID)
		return found, nil
	})
	if err != nil {
		return err
	}
	if !found {
		if id != "" {
			return fmt.Errorf("no agent session %s; list sessions with: wgo agent status", id)
		}
		fmt.Fprintf(w, "no agent session for %s\n", where)
		return nil
	}
	fmt.Fprintf(w, "cleared agent session %s (%s in %s)\n", removed.ID, removed.Tool, removed.WorktreePath)
	return nil
}

// agentSessionJSON is the machine-readable form of a session.
type agentSessionJSON struct {
	ID                string    `json:"id"`
	Tool              string    `json:"tool"`
	Status            string    `json:"status"`
	Liveness          string    `json:"liveness"`
	Source            string    `json:"source"`
	Workspace         string    `json:"workspace"`
	MountedWorkspaces []string  `json:"mounted_workspaces,omitempty"`
	Repo              string    `json:"repo,omitempty"`
	Bookmark          string    `json:"bookmark,omitempty"`
	Focus             string    `json:"focus,omitempty"`
	Theme             string    `json:"theme,omitempty"`
	PID               int       `json:"pid,omitempty"`
	StartTime         time.Time `json:"start_time"`
	LastActivity      time.Time `json:"last_activity"`
	Conflicts         []string  `json:"conflicts,omitempty"`
}

func sessionJSON(o store.ObservedSession, conflicts []string) agentSessionJSON {
	return agentSessionJSON{
		ID: o.ID, Tool: o.Tool, Status: string(o.Status), Liveness: string(o.Liveness),
		Source: string(o.Source), Workspace: o.WorktreePath, MountedWorkspaces: o.MountedWorkspaces, Repo: o.RepoPath,
		Bookmark: o.Branch, Focus: o.Focus, Theme: o.ThemeID, PID: o.PID,
		StartTime: o.StartTime, LastActivity: o.LastActivity, Conflicts: conflicts,
	}
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func runAgentStatus(w io.Writer, asJSON bool) error {
	s, err := store.New()
	if err != nil {
		return err
	}
	state, err := s.LoadState()
	if err != nil {
		return err
	}
	now := agentNow()
	observed := state.ObserveAgentSessions(now, agentPolicy())
	conflicts := store.AgentConflicts(observed)
	// Group by workspace; within one, most recently active first (the order
	// ObserveAgentSessions returns).
	sort.SliceStable(observed, func(i, j int) bool { return observed[i].WorktreePath < observed[j].WorktreePath })

	if asJSON {
		out := make([]agentSessionJSON, 0, len(observed))
		for _, o := range observed {
			out = append(out, sessionJSON(o, conflicts[o.ID]))
		}
		return writeJSON(w, out)
	}
	if len(observed) == 0 {
		fmt.Fprintln(w, "No active agent sessions.")
		return nil
	}

	// Mark the current workspace when it is a jj repo (best-effort).
	current, err := workspaceRoot()
	if err != nil {
		current = ""
	}
	for _, o := range observed {
		location := o.WorktreePath
		if location == "" && len(o.MountedWorkspaces) > 1 {
			location = fmt.Sprintf("(%d mounted workspaces)", len(o.MountedWorkspaces))
		}
		branch := o.Branch
		if branch == "" {
			branch = "(no bookmark)"
		}
		var notes []string
		if o.Focus != "" {
			notes = append(notes, "editing in "+filepath.Base(o.Focus))
		}
		if o.WorktreePath == "" && len(o.MountedWorkspaces) > 1 {
			notes = append(notes, "mounted: "+strings.Join(o.MountedWorkspaces, ", "))
		}
		if o.ThemeID != "" {
			notes = append(notes, "theme "+o.ThemeID)
		}
		switch o.Liveness {
		case store.LivenessLive:
			notes = append(notes, fmt.Sprintf("quiet %s, process alive", quietFor(now, o.LastActivity)))
		case store.LivenessUncertain:
			if (o.Tool == "antigravity" || o.Tool == "opencode") && o.Source == store.SourceHook {
				notes = append(notes, fmt.Sprintf("uncertain: quiet %s, shared process cannot confirm this conversation", quietFor(now, o.LastActivity)))
			} else {
				notes = append(notes, fmt.Sprintf("uncertain: quiet %s, no process to check", quietFor(now, o.LastActivity)))
			}
		}
		if o.Source == store.SourceInferred {
			notes = append(notes, "inferred")
		}
		if current != "" && o.WorktreePath == current {
			notes = append(notes, "current")
		}
		line := fmt.Sprintf("🤖 %-8s %-8s %s  %s  since %s  session %s",
			o.Tool, o.Status, location, branch, formatTime(o.StartTime), o.ID)
		if len(notes) > 0 {
			line += "  (" + strings.Join(notes, "; ") + ")"
		}
		if c := conflicts[o.ID]; len(c) > 0 {
			line += "  ⚠ same bookmark as " + strings.Join(c, ", ")
		}
		fmt.Fprintln(w, line)
	}
	return nil
}

func quietFor(now, last time.Time) string {
	return now.Sub(last).Round(time.Minute).String()
}

// detectAgent returns the agent name when wgo is running inside a recognized
// agent, or "" otherwise. Claude Code sets CLAUDECODE, Antigravity sets
// ANTIGRAVITY_AGENT, and OpenCode sets OPENCODE or OPENCODE_SESSION_ID.
func detectAgent() string {
	if os.Getenv("CLAUDECODE") != "" {
		return "claude"
	}
	if os.Getenv("ANTIGRAVITY_AGENT") != "" {
		return "antigravity"
	}
	if os.Getenv("OPENCODE") != "" || os.Getenv("OPENCODE_SESSION_ID") != "" {
		return "opencode"
	}
	return ""
}

// heartbeatAgent is the implicit heartbeat on the `wgo .`/statusline hot path.
// It is env-detected, best-effort, throttled, and local-disk only (no network,
// no subprocess). It never prints: errors are logged under WGO_DEBUG (see
// warnAgentState for why).
//
// branch is the workspace's bookmark ("" for none). branchKnown is false when
// the lookup failed, which keeps the recorded bookmark rather than clearing it.
//
// When the workspace has a hook- or command-managed session for the same tool
// that can be this agent's (see ownSession), it refreshes that session (last
// activity and bookmark, never its status) and drops the inferred session if
// it is this agent's duplicate (see dropInferredDuplicate). Otherwise it
// keeps an inferred session, keyed by OpenCode's session ID when available
// or by tool and workspace otherwise. It records the agent process and
// expires on the quiet timeout. A
// crashed session, or another agent's, is never refreshed, so one agent's
// statusline cannot keep it looking active.
func heartbeatAgent(wsRoot, repoPath, branch string, branchKnown bool) {
	name := detectAgent()
	if name == "" || wsRoot == "" {
		return
	}
	s, err := store.New()
	if err != nil {
		debugf("agent heartbeat: %v", err)
		return
	}
	// This agent's process, found only when a decision needs it.
	self := sync.OnceValues(func() (int, int64) { return agentProcess(name, 0) })
	// OpenCode's session ID distinguishes conversations that share a daemon
	// process. It also lets a hook adopt an earlier inferred heartbeat by ID.
	inferredID := store.InferredAgentSessionID(name, wsRoot)
	openCodeSessionID := ""
	if name == "opencode" {
		if id := os.Getenv("OPENCODE_SESSION_ID"); len(id) > len("ses_") && strings.HasPrefix(id, "ses_") && store.ValidAgentSessionID(id) {
			openCodeSessionID, inferredID = id, id
		}
	}
	// MutateState holds a lock across load+save so this hot-path write can't
	// clobber a concurrent state mutation. Returning changed=false (throttled,
	// nothing pruned) skips the write entirely.
	err = s.MutateState(func(state *store.State) (bool, error) {
		now := agentNow()
		changed := state.PruneAgentSessions(now, agentPolicy()) > 0

		if openCodeSessionID != "" {
			return heartbeatOpenCodeSession(state, openCodeSessionID, wsRoot, repoPath, branch, branchKnown, now, self, changed)
		}

		var managed []store.AgentSession
		var inferred *store.AgentSession
		for _, sess := range state.AgentSessionsIn(wsRoot) {
			if sess.Tool != name {
				continue
			}
			if sess.Source != store.SourceInferred {
				managed = append(managed, sess)
			} else if sess.ID == inferredID {
				inferred = &sess
			}
		}
		if name == "opencode" && len(managed) > 0 {
			// OpenCode conversations share one daemon PID, so without
			// OPENCODE_SESSION_ID we cannot tell which managed conversation
			// owns this process; leave them alone and drop any inferred
			// duplicate in this workspace.
			if inferred != nil {
				pid, start := self()
				changed = dropInferredDuplicate(state, name, wsRoot, pid, start) || changed
			}
			return changed, nil
		}
		target := store.AgentSession{
			ID: inferredID, Tool: name,
			WorktreePath: wsRoot, RepoPath: repoPath, Branch: branch, Source: store.SourceInferred,
		}
		existing := inferred
		if own, ok := ownSession(managed, self); ok {
			if inferred != nil {
				pid, start := self()
				changed = dropInferredDuplicate(state, name, wsRoot, pid, start) || changed
			}
			// Refresh, don't clobber: only activity, bookmark and repo move.
			target = store.AgentSession{ID: own.ID, Tool: own.Tool, WorktreePath: own.WorktreePath, RepoPath: repoPath, Branch: branch}
			existing = &own
		}
		bookmarkChanged := branchKnown && (existing == nil || branch != existing.Branch)
		if existing != nil && now.Sub(existing.LastActivity) < heartbeatThrottle && !bookmarkChanged {
			return changed, nil
		}
		if target.Source == store.SourceInferred {
			target.PID, target.ProcStart = self()
		}
		saved, err := state.UpsertAgentSession(target, now)
		if err != nil {
			return false, err
		}
		if branchKnown {
			state.SetAgentBookmark(saved.ID, branch)
		}
		return true, nil
	})
	if err != nil {
		debugf("agent heartbeat: %v", err)
	}
}

// heartbeatOpenCodeSession handles an env-detected OpenCode heartbeat keyed by
// OPENCODE_SESSION_ID. Because sessionID is global across workspaces, it checks
// state by ID first so commands run from a child workspace of a group folder or
// from another directory (e.g. `wgo -C /mains/repo .`) cannot relocate or
// clobber an existing session's workspace and bookmark, and an exited explicit
// session is never resurrected.
func heartbeatOpenCodeSession(
	state *store.State,
	sessionID, wsRoot, repoPath, branch string,
	branchKnown bool,
	now time.Time,
	self func() (int, int64),
	changed bool,
) (bool, error) {
	cur := state.GetAgentSession(sessionID)
	if cur != nil {
		if cur.Source != store.SourceInferred {
			if proc.Check(procInspector, cur.PID, cur.ProcStart) == proc.Exited {
				return changed, nil
			}
			if cur.WorktreePath != wsRoot {
				if editedWorkspace(cur.WorktreePath, filepath.Join(wsRoot, "x")) != wsRoot {
					return changed, nil
				}
				if now.Sub(cur.LastActivity) < heartbeatThrottle {
					return changed, nil
				}
				if _, err := state.UpsertAgentSession(store.AgentSession{
					ID: cur.ID, Tool: cur.Tool, WorktreePath: cur.WorktreePath,
				}, now); err != nil {
					return false, err
				}
				return true, nil
			}
			if state.GetAgentSession(store.InferredAgentSessionID("opencode", wsRoot)) != nil {
				pid, start := self()
				changed = dropInferredDuplicate(state, "opencode", wsRoot, pid, start) || changed
			}
			bookmarkChanged := branchKnown && branch != cur.Branch
			if now.Sub(cur.LastActivity) < heartbeatThrottle && !bookmarkChanged {
				return changed, nil
			}
			saved, err := state.UpsertAgentSession(store.AgentSession{
				ID: cur.ID, Tool: cur.Tool, WorktreePath: cur.WorktreePath, RepoPath: repoPath, Branch: branch,
			}, now)
			if err != nil {
				return false, err
			}
			if branchKnown {
				state.SetAgentBookmark(saved.ID, branch)
			}
			return true, nil
		}
		if cur.WorktreePath != wsRoot {
			if editedWorkspace(cur.WorktreePath, filepath.Join(wsRoot, "x")) != wsRoot {
				return changed, nil
			}
			if now.Sub(cur.LastActivity) < heartbeatThrottle {
				return changed, nil
			}
			if _, err := state.UpsertAgentSession(store.AgentSession{
				ID: cur.ID, Tool: cur.Tool, WorktreePath: cur.WorktreePath, Source: store.SourceInferred,
			}, now); err != nil {
				return false, err
			}
			return true, nil
		}
		bookmarkChanged := branchKnown && branch != cur.Branch
		if now.Sub(cur.LastActivity) < heartbeatThrottle && !bookmarkChanged {
			return changed, nil
		}
	}
	pid, start := self()
	saved, err := state.UpsertAgentSession(store.AgentSession{
		ID: sessionID, Tool: "opencode",
		WorktreePath: wsRoot, RepoPath: repoPath, Branch: branch,
		Source: store.SourceInferred, PID: pid, ProcStart: start,
	}, now)
	if err != nil {
		return false, err
	}
	if branchKnown {
		state.SetAgentBookmark(saved.ID, branch)
	}
	return true, nil
}

// ownSession picks, from the managed sessions of one tool in one workspace
// (most recent first), the one belonging to the agent this process runs
// under, and reports false when none can be. A session whose recorded process
// is this agent's is its own. A session whose recorded process has exited is
// never picked, nor is one with a different running process when this
// agent's own process is known: refreshing those would keep a crashed or
// foreign session looking active. Otherwise the most recent session that
// might be its own (no process identity, or one that cannot be checked) is
// used. self returns this agent's process; it is called only when there is a
// session to compare.
func ownSession(managed []store.AgentSession, self func() (int, int64)) (store.AgentSession, bool) {
	if len(managed) == 0 {
		return store.AgentSession{}, false
	}
	pid, start := self()
	var maybe *store.AgentSession
	for i, sess := range managed {
		switch proc.Check(procInspector, sess.PID, sess.ProcStart) {
		case proc.Running:
			if sess.PID == pid && sess.ProcStart == start {
				return sess, true
			}
			if pid != 0 {
				continue // another live agent's
			}
		case proc.Exited:
			continue
		}
		if maybe == nil {
			maybe = &managed[i]
		}
	}
	if maybe == nil {
		return store.AgentSession{}, false
	}
	return *maybe, true
}

// agentWarnOut receives the hook's warnings. It is stdout, which Claude Code
// reads as hook JSON; a variable so tests can capture it.
var agentWarnOut io.Writer = os.Stdout

var agentStateWarned bool

// hookWarningEvents are the hook events (lower case) whose JSON systemMessage
// Claude Code shows the user. It discards the field on the others
// (SessionStart, Stop, Notification, SessionEnd), and it never shows stderr
// from a hook that exits 0.
var hookWarningEvents = map[string]bool{"posttooluse": true, "userpromptsubmit": true}

// hookWarnEvery is how often the hook repeats a warning about the same
// problem. Each hook event is its own process, so a marker file in ~/.wgo,
// not process memory, keeps the warning from repeating on every tool call.
const hookWarnEvery = time.Hour

// hookProblem is a hook failure whose message names something that varies
// between sessions, such as the directory, while the problem does not. Its
// warning is rate-limited under key instead of the message, so sessions in
// different directories that hit the same problem share one hourly warning.
type hookProblem struct {
	key string
	err error
}

func (p *hookProblem) Error() string { return p.err.Error() }
func (p *hookProblem) Unwrap() error { return p.err }

// warnAgentState reports a problem that keeps `wgo agent hook` from recording
// a session: a state file wgo cannot read or write (newer schema,
// unparseable, lock or write failure), or a workspace jj fails on. The hook
// still exits 0, so the warning is a JSON systemMessage on stdout, which
// Claude Code shows the user (not Claude). It is written only on
// hookWarningEvents, at most once per process, and at most once per
// hookWarnEvery for the same problem (its message, or a hookProblem's key);
// otherwise the problem is only logged under WGO_DEBUG.
//
// The `wgo .` and statusline paths (heartbeatAgent, resolveAgent) do not use
// it: their output lands in a shell prompt or an agent's tool output, so they
// log only under WGO_DEBUG. `wgo agent status` fails on a state file it cannot
// read or parse, but it reads newer-schema state and never writes, so for
// those problems the hook's warning is the only report.
func warnAgentState(event string, err error) {
	_ = warnAgentStateForTool("claude", event, err)
}

// warnAgentStateForTool reports a state/jj hook problem using the host agent's
// hook JSON contract, returning true if it wrote a JSON response to stdout.
// For Antigravity, PreInvocation supports injectSteps with metadata.user_markdown
// (rendered inline to the user without entering model context); all other
// Antigravity events require their standard response object instead.
func warnAgentStateForTool(tool, event string, err error) bool {
	debugf("agent hook %s: %v", event, err)
	problem := err.Error()
	var hp *hookProblem
	if errors.As(err, &hp) {
		problem = hp.key
	}
	if tool == "antigravity" {
		if agentStateWarned || !strings.EqualFold(event, "preinvocation") || !claimHookWarning(problem) {
			return false
		}
		agentStateWarned = true
		type sysMsg struct {
			SystemMessage string            `json:"systemMessage"`
			Metadata      map[string]string `json:"metadata,omitempty"`
		}
		type step struct {
			SystemMessage sysMsg `json:"systemMessage"`
		}
		out, _ := json.Marshal(struct {
			InjectSteps []step `json:"injectSteps"`
		}{
			InjectSteps: []step{{
				SystemMessage: sysMsg{
					SystemMessage: "",
					Metadata: map[string]string{
						"user_markdown": "wgo agent hook: could not record this session: " + err.Error(),
					},
				},
			}},
		})
		fmt.Fprintf(agentWarnOut, "%s\n", out)
		return true
	}
	if agentStateWarned || !hookWarningEvents[strings.ToLower(event)] || !claimHookWarning(problem) {
		return false
	}
	agentStateWarned = true
	out, _ := json.Marshal(struct {
		SystemMessage string `json:"systemMessage"`
	}{"wgo agent hook: could not record this session: " + err.Error()})
	fmt.Fprintf(agentWarnOut, "%s\n", out)
	return true
}

// claimHookWarning reports whether a warning about problem is due, and if so
// records it in ~/.wgo/agent-hook-warning.json, which maps every problem
// warned about in the last hookWarnEvery to when. Remembering only the last
// one would let two sessions with different problems take turns to warn on
// every event. A marker that cannot be read or written leaves the warning
// due, so a broken ~/.wgo is still reported.
func claimHookWarning(problem string) bool {
	s, err := store.New()
	if err != nil {
		return true
	}
	path := filepath.Join(s.BaseDir(), "agent-hook-warning.json")
	now := agentNow()
	// A time ahead of now (the clock went back) does not hold a warning off.
	recent := func(t time.Time) bool { d := now.Sub(t); return d >= 0 && d < hookWarnEvery }
	warned := map[string]time.Time{}
	if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &warned) != nil {
		warned = map[string]time.Time{}
	}
	if recent(warned[problem]) {
		return false
	}
	for p, t := range warned {
		if !recent(t) {
			delete(warned, p)
		}
	}
	warned[problem] = now
	data, err := json.Marshal(warned)
	if err == nil {
		err = s.EnsureDir()
	}
	if err == nil {
		err = os.WriteFile(path, data, 0o644)
	}
	if err != nil {
		debugf("agent hook: recording warning in %s: %v", path, err)
	}
	return true
}

// resolveAgent returns the most recently active visible session in wsRoot for
// the single-agent glyph, or nil.
func resolveAgent(wsRoot string) *models.AgentRef {
	if wsRoot == "" {
		return nil
	}
	s, err := store.New()
	if err != nil {
		debugf("resolve agent: %v", err)
		return nil
	}
	state, err := s.LoadState()
	if err != nil {
		debugf("resolve agent: %v", err)
		return nil
	}
	var ref *models.AgentRef
	for _, o := range state.ObserveAgentSessions(agentNow(), agentPolicy()) {
		if o.WorktreePath != wsRoot {
			continue
		}
		if ref != nil {
			ref.Others++
			continue
		}
		ref = &models.AgentRef{
			Name: o.Tool, Since: o.StartTime, Session: o.ID,
			Status: string(o.Status), Uncertain: o.Liveness == store.LivenessUncertain,
		}
	}
	return ref
}
