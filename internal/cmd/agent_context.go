package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dmihalcik-virtru/wgo/internal/effort"
	"github.com/dmihalcik-virtru/wgo/internal/github"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/plan"
	"github.com/dmihalcik-virtru/wgo/internal/spec"
	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/spf13/cobra"
)

const agentContextMaxBytes = 4096

var agentContextCmd = &cobra.Command{
	Use:   "context",
	Short: "Print local workspace task context for an agent",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, _ []string) {
		if sessionStart, _ := cmd.Flags().GetBool("session-start"); sessionStart {
			writeSessionStartContext(cmd.InOrStdin(), cmd.OutOrStdout())
			return
		}
		if cwd, err := resolveCwd(); err == nil {
			fmt.Fprint(cmd.OutOrStdout(), agentContext(cwd))
		}
	},
}

func init() {
	agentCmd.AddCommand(agentContextCmd)
	agentContextCmd.Flags().Bool("session-start", false, "Read Codex or Claude Code SessionStart JSON on stdin and return hook JSON")
}

func writeSessionStartContext(r io.Reader, w io.Writer) {
	var event struct {
		Name string `json:"hook_event_name"`
		Cwd  string `json:"cwd"`
	}
	if err := json.NewDecoder(io.LimitReader(r, 64<<10)).Decode(&event); err != nil ||
		event.Name != "SessionStart" || !filepath.IsAbs(event.Cwd) {
		return
	}
	if summary := agentContext(event.Cwd); summary != "" {
		_ = json.NewEncoder(w).Encode(map[string]map[string]string{
			"hookSpecificOutput": {"hookEventName": "SessionStart", "additionalContext": summary},
		})
	}
}

func agentContext(cwd string) string {
	ctx, cancel := context.WithTimeout(context.Background(), workspaceLookupTimeout)
	defer cancel()
	jjc := jj.NewCLI().ReadAtHead().WithContext(ctx)
	root, err := workspaceRootWith(jjc, cwd)
	var members []string
	var summary string
	groupTicket := ""
	switch {
	case err == nil:
		members = []string{root}
	case errors.Is(err, errNotJJRepo):
		dir, err := filepath.Abs(cwd)
		if err != nil {
			return ""
		}
		members = groupWorkspaces(dir)
		if len(members) == 0 {
			return ""
		}
		groupTicket = spec.ParseTicketFromBranch(filepath.Base(dir))
		appendAgentContext(&summary, "Workspace group: %q", dir)
		if len(members) > groupMemberCap {
			appendAgentContext(&summary, "Showing the first %d of %d workspaces", groupMemberCap, len(members))
			members = members[:groupMemberCap]
		}
	default:
		return ""
	}

	workspaces := make([]effort.WorkspaceInfo, len(members))
	var wg sync.WaitGroup
	for i, root := range members {
		wg.Go(func() {
			repo, err := jjc.MainWorkspaceRoot(root)
			if err != nil {
				repo = root
			}
			branch, known := bookmarkOf(jjc, root)
			workspaces[i] = effort.WorkspaceInfo{Path: root, MainRepoPath: repo, Bookmark: branch, BookmarkErr: !known}
		})
	}
	wg.Wait()

	s, _ := store.New()
	p := &plan.Plan{}
	st := store.NewState()
	planPath := ""
	if s != nil {
		planPath = s.PlanPath()
		if content, err := s.LoadPlan(); err == nil {
			if parsed, err := plan.Parse(content); err == nil {
				p = parsed
			}
		}
		if state, err := s.LoadState(); err == nil {
			st = state
		}
	}
	byWorkspace := contextEfforts(st, p, workspaces)
	for _, ws := range workspaces {
		summarizeWorkspace(&summary, ws, groupTicket, byWorkspace[ws.Path], p, planPath, st)
	}
	return summary
}

// Attribute using locally known clones, without a global discovery scan.
func contextEfforts(st *store.State, p *plan.Plan, workspaces []effort.WorkspaceInfo) map[string]effort.MergedEffort {
	clones := make([]effort.MainCloneInfo, 0, len(st.Repos)+len(workspaces))
	for repo, info := range st.Repos {
		owner, name, _ := strings.Cut(github.SlugFromRemoteURL(info.RemoteURL), "/")
		clones = append(clones, effort.MainCloneInfo{Path: repo, Name: filepath.Base(repo), Owner: owner, Repo: name})
	}
	for _, ws := range workspaces {
		repo := ws.MainRepoPath
		if _, ok := st.Repos[repo]; !ok {
			clones = append(clones, effort.MainCloneInfo{Path: repo, Name: filepath.Base(repo), Owner: filepath.Base(filepath.Dir(repo)), Repo: filepath.Base(repo)})
		}
	}
	efforts, _ := effort.MergeEfforts(st.Efforts, p.Efforts)
	attribution := effort.AttributeWorkspaces(workspaces, clones, efforts, nil)
	byWorkspace := make(map[string]effort.MergedEffort)
	for id, group := range attribution.Grouped {
		e, ok := efforts[id]
		if !ok {
			continue // a ticket-derived group, not a named effort
		}
		for _, ws := range group {
			byWorkspace[ws.Path] = e
		}
	}
	return byWorkspace
}

func summarizeWorkspace(summary *string, ws effort.WorkspaceInfo, groupTicket string, e effort.MergedEffort, p *plan.Plan, planPath string, st *store.State) {
	appendAgentContext(summary, "Workspace: %q", ws.Path)
	if ws.Bookmark != "" {
		appendAgentContext(summary, "Bookmark: %q", ws.Bookmark)
	}
	if e.Name != "" {
		appendAgentContext(summary, "Effort: %q", oneLine(e.Name, 100))
	}
	repo := filepath.Base(ws.MainRepoPath)
	entry, line := p.FindBranchLine(func(e plan.BranchEntry) bool {
		return e.Repo == repo && ws.Bookmark != "" && e.Branch == ws.Bookmark
	})
	linkedSpec := entry.SpecPath
	if ann := st.LookupAnnotation(ws.MainRepoPath, ws.Path, ws.Bookmark); ann != nil && linkedSpec == "" {
		linkedSpec = ann.SpecPath
	}
	for _, candidate := range []string{filepath.Base(linkedSpec), ws.Bookmark, groupTicket} {
		if specPath, err := spec.FindByBranch(ws.Path, candidate); err == nil {
			appendAgentContext(summary, "Spec: %q", specPath)
			break
		}
	}
	tasks := p.GetTasksForBranch(repo, ws.Bookmark)
	switch {
	case line > 0:
		appendAgentContext(summary, "Plan: %q (line %d)", planPath, line)
	case len(tasks) > 0 || e.Source == effort.SourcePlan || e.Source == effort.SourceBoth:
		appendAgentContext(summary, "Plan: %q", planPath)
	}
	if entry.Reason != "" {
		appendAgentContext(summary, "Purpose: %q", oneLine(entry.Reason, 160))
	}
	for _, task := range tasks {
		if task.IsPending() {
			appendAgentContext(summary, "Next pending task: %q", oneLine(task.Text, 160))
			break
		}
	}
}

// Keep complete lines and leave room for the SessionStart JSON envelope.
func appendAgentContext(summary *string, format string, args ...any) {
	next := *summary + fmt.Sprintf(format, args...) + "\n"
	encoded, _ := json.Marshal(next)
	if len(encoded) <= agentContextMaxBytes-128 {
		*summary = next
	}
}
