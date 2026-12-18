package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/links"
	"github.com/dmihalcik-virtru/wgo/internal/plan"
	"github.com/dmihalcik-virtru/wgo/internal/spec"
	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/dmihalcik-virtru/wgo/models"
	"github.com/spf13/cobra"
)

var (
	dotJSON      bool
	dotPorcelain bool
	dotExitCode  bool
	dotRefresh   bool
)

// dotCmd represents the `wgo .` command.
var dotCmd = &cobra.Command{
	Use:   ".",
	Short: "Show current work context",
	Long: `Shows the current branch, status, remote tracking, and last commit
for the repository in the current directory.`,
	Run: func(cmd *cobra.Command, args []string) {
		dirty, err := showContext()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		if dotExitCode && dirty {
			os.Exit(1)
		}
	},
}

func init() {
	rootCmd.AddCommand(dotCmd)
	dotCmd.Flags().BoolVar(&dotJSON, "json", false, "JSON output")
	dotCmd.Flags().BoolVar(&dotPorcelain, "porcelain", false, "Print only the status word (clean, modified, staged, conflict)")
	dotCmd.Flags().BoolVar(&dotExitCode, "exit-code", false, "Exit 1 if working tree is dirty")
	dotCmd.Flags().BoolVar(&dotRefresh, "refresh", false, "Bypass the on-disk caches and fetch fresh PR and Jira status")
}

// showContext resolves the current work context once and renders it in the
// requested format. Returns (dirty, error).
func showContext() (bool, error) {
	cwd, err := resolveCwd()
	if err != nil {
		return false, err
	}
	// Best-effort, as for the statusline: config supplies the Jira site and
	// the [jira.fields] a cold-miss or --refresh Jira fetch writes with. On a
	// failure Init leaves the built-in defaults.
	_ = config.Init()

	opts := defaultContextOptions()
	opts.Refresh = dotRefresh
	ctx, err := buildContextOpts(cwd, opts)
	if err != nil {
		return false, err
	}

	switch {
	case dotPorcelain:
		fmt.Println(ctx.Status)
	case dotJSON:
		return ctx.Dirty, renderJSON(os.Stdout, ctx)
	default:
		renderText(os.Stdout, ctx, isTerminal())
	}

	return ctx.Dirty, nil
}

// contextOptions controls which expensive resolvers buildContextOpts runs, so
// the prompt hot path (statusline) can skip the network and the filesystem walk.
type contextOptions struct {
	// LocalOnly resolves PRs from the on-disk cache instead of a synchronous
	// GitHub call. A cache miss yields no PR segment (never blocks).
	LocalOnly bool
	// Siblings enables the parent-directory filesystem walk.
	Siblings bool
	// Refresh forces a synchronous PR fetch and writes it back to the cache,
	// even in LocalOnly mode (used by the background warmer).
	Refresh bool
}

// defaultContextOptions preserves historical `wgo .` behavior: synchronous PR
// fetch plus the sibling walk.
func defaultContextOptions() contextOptions {
	return contextOptions{Siblings: true}
}

// buildContext resolves the full work context for the workspace at cwd with the
// default (`wgo .`) options.
func buildContext(cwd string) (*models.Context, error) {
	return buildContextOpts(cwd, defaultContextOptions())
}

// buildContextOpts resolves the full work context for the workspace at cwd. It
// performs no stdout I/O: every field the text renderer displays is populated
// here so the text and JSON projections can never drift.
func buildContextOpts(cwd string, opts contextOptions) (*models.Context, error) {
	jjc := jj.NewCLI()

	if !jjc.IsRepo(cwd) {
		return nil, errNotJJRepo
	}

	wsRoot, err := jjc.Root(cwd)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace root: %w", err)
	}
	repoPath, err := jjc.MainWorkspaceRoot(cwd)
	if err != nil {
		repoPath = wsRoot
	}
	repoName := filepath.Base(repoPath)

	bookmark, bookmarkKnown := bookmarkOf(jjc, cwd)
	branch := bookmark
	if branch == "" {
		branch = "(no bookmark)"
	}

	jjStatus, err := jjc.Status(cwd)
	if err != nil {
		return nil, fmt.Errorf("failed to get jj status: %w", err)
	}
	status := models.GitStatus{
		Modified: len(jjStatus.Modified),
		Added:    len(jjStatus.Added),
		Deleted:  len(jjStatus.Deleted),
	}

	commit := models.CommitInfo{}
	if entries, err := jjc.Log(cwd, "@-"); err == nil && len(entries) > 0 {
		line, _, _ := strings.Cut(entries[0].Description, "\n")
		commit = models.CommitInfo{
			Hash:    entries[0].CommitID,
			Message: strings.TrimSpace(line),
			Author:  entries[0].AuthorEmail,
			Date:    entries[0].AuthorTimestamp,
		}
	}

	ahead, behind := 0, 0
	syncUnknown := false
	if branch != "(no bookmark)" {
		if a, b, err := jjc.AheadBehind(cwd, branch); err == nil {
			ahead, behind = a, b
		} else {
			// AheadBehind returns (0,0,nil) for the legitimate "no remote
			// bookmark to compare" case, so a non-nil error is a genuine
			// failure: don't fabricate a "↑0 ↓0" in-sync reading.
			syncUnknown = true
		}
	}

	remoteURL := "(no remote)"
	if remotes, err := jjc.RemoteURLs(cwd); err == nil {
		if url := remotes["origin"]; url != "" {
			remoteURL = url
		}
	} else {
		// A genuine command failure, distinct from "no remote configured"
		// (which returns an empty map with a nil error).
		remoteURL = "(remote lookup failed)"
	}

	ctx := &models.Context{
		SchemaVersion: models.ContextSchemaVersion,
		Repo:          repoName,
		RepoURL:       links.RepoURL(remoteURL),
		Branch:        branch,
		Status:        statusWord(status),
		Changes:       status,
		Dirty:         isDirty(status),
		Ahead:         ahead,
		Behind:        behind,
		SyncUnknown:   syncUnknown,
		Remote:        remoteURL,
		BranchURL:     links.BranchURL(remoteURL, branch),
		Commit: models.CommitInfo{
			// Full hash builds the URL; the displayed/serialized hash is truncated.
			Hash:    truncateHash(commit.Hash),
			Message: commit.Message,
			Author:  commit.Author,
			Date:    commit.Date,
			URL:     links.CommitURL(remoteURL, commit.Hash),
		},
	}

	// PRs for the current branch. In LocalOnly mode these come from the
	// on-disk cache (no network); otherwise a synchronous fetch warms it.
	ctx.PRs, ctx.PRLookup = prLookup(resolvePRs(cwd, remoteURL, branch, opts))

	// Tasks linked to this branch from the plan file.
	if s, err := store.New(); err == nil {
		if planContent, err := s.LoadPlan(); err == nil {
			if p, err := plan.Parse(planContent); err == nil {
				for _, task := range p.GetTasksForBranch(repoName, branch) {
					ctx.Tasks = append(ctx.Tasks, models.TaskRef{
						Bullet: string(task.Bullet),
						Text:   task.Text,
					})
				}
			}
		}
	}

	// Spec for ticket branches. Resolved against the workspace root (not cwd)
	// so `wgo .` finds spec/<TICKET>.md when run from a subdirectory.
	if ticket := spec.ParseTicketFromBranch(branch); ticket != "" {
		ctx.Ticket = ticket
		var autoSite string
		ctx.JiraStatus, ctx.JiraAssignee, autoSite = resolveJiraStatus(ticket, opts)
		ctx.TicketURL = ticketURL(ticket, remoteURL, autoSite)
		specPath, err := spec.FindByTicket(wsRoot, ticket)
		switch {
		case err != nil:
			ctx.SpecMissing = true
		default:
			if sf, err := spec.Parse(specPath); err == nil {
				rel, _ := filepath.Rel(wsRoot, specPath)
				ctx.Spec = &models.SpecRef{
					Path:    rel,
					Status:  string(sf.Frontmatter.Status),
					Updated: sf.Frontmatter.Updated.Format("2006-01-02"),
				}
			} else {
				// File exists but frontmatter is malformed: surface a distinct
				// warning instead of silently dropping the spec line.
				ctx.SpecUnreadable = true
			}
		}
	}

	// Agent session for this workspace. The env-detected heartbeat refreshes
	// the Claude Code session here (or keeps an inferred one); resolveAgent
	// then surfaces the most recently active visible session.
	heartbeatAgent(wsRoot, repoPath, bookmark, bookmarkKnown)
	ctx.Agent = resolveAgent(wsRoot)

	// A rig checkout is pinned, bookmark-less source, so most of the above
	// reads as a workspace in a bad state rather than one working as intended.
	ctx.Rig = resolveRigRef(wsRoot)

	if opts.Siblings {
		ctx.Siblings, ctx.SiblingsOverflow = gatherSiblings(jjc, cwd)
	}

	return ctx, nil
}

// ticketURL returns a browse/issue link for a ticket id, or "" when it can't
// be resolved. A GH-<n> ticket (from a gh-<n> branch) links to a GitHub issue
// on the repo's remote; any other key ([A-Z]+-<n>) links to the configured
// Jira site (config.Jira.Site), falling back to autoSite (the twg-detected
// host cached alongside the ticket's status by resolveJiraStatus) when the
// config doesn't set one. Nil-safe when config is not initialized.
func ticketURL(ticket, remoteURL, autoSite string) string {
	if num, ok := strings.CutPrefix(ticket, "GH-"); ok {
		if n, err := strconv.Atoi(num); err == nil {
			return links.IssueURL(remoteURL, n)
		}
		return ""
	}
	site := autoSite
	if cfg := config.Get(); cfg != nil && cfg.Jira.Site != "" {
		site = cfg.Jira.Site
	}
	return links.JiraIssueURL(site, ticket)
}

// prBracket builds the "[OPEN ✓ CI:green]" annotation for a PR line: the state
// word (DRAFT when draft), an optional review glyph, and an optional CI segment
// hyperlinked (when tty) to the per-state target. Absent markers are omitted.
func prBracket(pr models.PRRef, tty bool) string {
	parts := []string{strings.ToUpper(prStateWord(pr))}
	if g := reviewGlyph(pr.ReviewDecision); g != "" {
		parts = append(parts, g)
	}
	if ci := ciWord(pr.Checks.State); ci != "" {
		parts = append(parts, links.Link(pr.Checks.URL, "CI:"+ci, tty))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

// prLookupWarning phrases a PR-lookup failure. With a prior successful fetch
// the PR lines above it are real (just old), so the warning dates them; with no
// prior fetch there is nothing above it and the warning stands alone.
func prLookupWarning(l models.PRLookupRef) string {
	cause := oneLine(l.Error, 160)
	if l.FetchedAt != nil {
		return fmt.Sprintf("shown from %s — refresh failed: %s", formatTime(*l.FetchedAt), cause)
	}
	return fmt.Sprintf("lookup failed: %s", cause)
}

// oneLine flattens s onto a single line of at most max runes.
//
// GitHub API errors embed the raw response body, which is pretty-printed JSON
// spanning several lines. Interpolated as-is into a "pr:" row that shatters the
// aligned key-value layout, so the renderer clamps it rather than trusting the
// error to be terse. The cache and --json keep the untruncated text.
func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		return strings.TrimRight(string(r[:max]), " ") + "…"
	}
	return s
}

// ciWord maps a CI rollup state to the word shown after "CI:" in text output,
// or "" for none/unknown (so the segment is dropped).
func ciWord(state string) string {
	switch strings.ToLower(state) {
	case "success":
		return "green"
	case "failure":
		return "red"
	case "pending":
		return "pending"
	}
	return ""
}

// renderText writes the human-readable context. tty controls OSC8 hyperlinks.
func renderText(w io.Writer, c *models.Context, tty bool) {
	// First, because it reframes every line below it: in a rig there is no
	// bookmark, nothing to be ahead or behind of, and no PR to look for.
	if c.Rig != nil {
		fmt.Fprintf(w, "rig:    ⚓ %s — pinned source, not branch work\n", rigRefLabel(*c.Rig))
	}
	fmt.Fprintf(w, "repo:   %s\n", links.Link(c.RepoURL, c.Repo, tty))
	fmt.Fprintf(w, "branch: %s\n", links.Link(c.BranchURL, c.Branch, tty))
	fmt.Fprintf(w, "status: %s\n", formatStatus(c.Changes))
	fmt.Fprintf(w, "remote: %s\n", formatRemote(c.Ahead, c.Behind, c.Remote, c.SyncUnknown))
	fmt.Fprintf(w, "commit: %s %s (%s)\n",
		links.Link(c.Commit.URL, c.Commit.Hash, tty),
		c.Commit.Message,
		formatTime(c.Commit.Date))

	for _, pr := range c.PRs {
		label := fmt.Sprintf("#%d %s", pr.Number, pr.Title)
		fmt.Fprintf(w, "pr:     %s %s\n", links.Link(pr.URL, label, tty), prBracket(pr, tty))
	}
	if c.PRLookup != nil {
		fmt.Fprintf(w, "pr:     ⚠ %s\n", prLookupWarning(*c.PRLookup))
	}

	for _, t := range c.Tasks {
		fmt.Fprintf(w, "task:   %s %s\n", t.Bullet, t.Text)
	}

	if c.Ticket != "" {
		jiraSuffix := ""
		if c.JiraStatus != "" {
			jiraSuffix = " [" + c.JiraStatus + "]"
		}
		switch {
		case c.Spec != nil:
			fmt.Fprintf(w, "spec:   📄 %s (%s, updated %s)%s\n",
				c.Spec.Path, c.Spec.Status, c.Spec.Updated, jiraSuffix)
		case c.SpecUnreadable:
			fmt.Fprintf(w, "spec:   ⚠ spec/%s.md present but unreadable (malformed frontmatter)%s\n", c.Ticket, jiraSuffix)
		case c.SpecMissing:
			fmt.Fprintf(w, "spec:   ⚠ no spec (run: wgo spec new %s)%s\n", c.Ticket, jiraSuffix)
		case c.JiraStatus != "":
			// A ticket with a live status but no spec line still shows the status.
			fmt.Fprintf(w, "ticket: %s%s\n", c.Ticket, jiraSuffix)
		}
		if c.JiraAssignee != "" {
			if c.JiraStatus != "" {
				fmt.Fprintf(w, "jira:   %s · @%s\n", c.JiraStatus, c.JiraAssignee)
			} else {
				// No status but a known assignee: drop the empty "· " prefix
				// rather than render "jira:    · @name".
				fmt.Fprintf(w, "jira:   @%s\n", c.JiraAssignee)
			}
		}
	}

	if c.Agent != nil {
		fmt.Fprintf(w, "agent:  🤖 %s%s (since %s)%s\n", c.Agent.Name, agentStatusSuffix(c.Agent),
			formatTime(c.Agent.Since), agentOthersSuffix(c.Agent))
	}

	if len(c.Siblings) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Workspace siblings:")
		for _, s := range c.Siblings {
			fmt.Fprintf(w, "  %-12s %s   %s\n", s.Name+"/", s.Branch, s.Status)
		}
		if c.SiblingsOverflow > 0 {
			fmt.Fprintf(w, "  (…and %d more)\n", c.SiblingsOverflow)
		}
	}
}

// renderJSON writes the context as an indented, versioned JSON projection.
func renderJSON(w io.Writer, c *models.Context) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(c)
}

// gatherSiblings enumerates jj repos/workspaces in the parent directory of the
// current workspace, capping the returned list at 10 and reporting how many
// additional repos were found beyond the cap.
func gatherSiblings(jjc jj.Client, cwd string) ([]models.SiblingRef, int) {
	wsRoot, err := jjc.Root(cwd)
	if err != nil {
		return nil, 0
	}
	parentDir := filepath.Dir(wsRoot)

	entries, err := os.ReadDir(parentDir)
	if err != nil {
		return nil, 0
	}

	const maxDisplay = 10

	var siblings []models.SiblingRef
	overflow := 0

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(parentDir, e.Name())
		if p == wsRoot {
			continue
		}
		if !jjc.IsRepo(p) {
			continue
		}
		if len(siblings) >= maxDisplay {
			overflow++
			continue
		}
		branch := currentBookmark(jjc, p)
		st, _ := jjc.Status(p)
		statusStr := "clean"
		if !st.Clean {
			statusStr = formatStatus(models.GitStatus{
				Modified: len(st.Modified),
				Added:    len(st.Added),
				Deleted:  len(st.Deleted),
			})
		}
		siblings = append(siblings, models.SiblingRef{Name: e.Name(), Branch: branch, Status: statusStr})
	}

	return siblings, overflow
}

func isDirty(status models.GitStatus) bool {
	return status.Modified > 0 || status.Added > 0 || status.Deleted > 0 ||
		status.Staged > 0 || status.Untracked > 0 || status.Conflicts > 0
}

func statusWord(status models.GitStatus) string {
	if status.Conflicts > 0 {
		return "conflict"
	}
	if status.Staged > 0 {
		return "staged"
	}
	if status.Modified > 0 || status.Added > 0 || status.Deleted > 0 || status.Untracked > 0 {
		return "modified"
	}
	return "clean"
}

func formatStatus(status models.GitStatus) string {
	parts := []string{}

	if status.Modified > 0 {
		parts = append(parts, fmt.Sprintf("%d modified", status.Modified))
	}
	if status.Added > 0 {
		parts = append(parts, fmt.Sprintf("%d added", status.Added))
	}
	if status.Deleted > 0 {
		parts = append(parts, fmt.Sprintf("%d deleted", status.Deleted))
	}
	if status.Staged > 0 {
		parts = append(parts, fmt.Sprintf("%d staged", status.Staged))
	}
	if status.Untracked > 0 {
		parts = append(parts, fmt.Sprintf("%d untracked", status.Untracked))
	}
	if status.Conflicts > 0 {
		parts = append(parts, fmt.Sprintf("%d conflicted", status.Conflicts))
	}

	if len(parts) == 0 {
		return "clean"
	}

	return strings.Join(parts, ", ")
}

func formatRemote(ahead, behind int, url string, syncUnknown bool) string {
	var arrows string
	switch {
	case syncUnknown:
		// Ahead/behind lookup failed: don't fabricate an in-sync reading.
		arrows = "↑? ↓?"
	case ahead > 0 || behind > 0:
		if ahead > 0 {
			arrows = fmt.Sprintf("↑%d ", ahead)
		}
		if behind > 0 {
			arrows = fmt.Sprintf("%s↓%d", arrows, behind)
		}
	default:
		arrows = "↑0 ↓0"
	}

	// Sentinel URLs like "(no remote)" or "(remote lookup failed)" are not real
	// remotes; render them plainly rather than as "origin/(...)".
	if strings.HasPrefix(url, "(") {
		return fmt.Sprintf("%s %s", arrows, url)
	}

	repoDisplay := url
	if idx := strings.LastIndex(url, "/"); idx != -1 {
		repoDisplay = strings.TrimSuffix(url[idx+1:], ".git")
	}

	return fmt.Sprintf("%s (origin/%s)", arrows, repoDisplay)
}

func truncateHash(hash string) string {
	if len(hash) > 7 {
		return hash[:7]
	}
	return hash
}

// agentStatusSuffix renders a session's reported status for `wgo .`, e.g.
// " waiting" or " (uncertain)". Unknown status renders nothing.
func agentStatusSuffix(a *models.AgentRef) string {
	out := ""
	if a.Status != "" && a.Status != "unknown" {
		out += " " + a.Status
	}
	if a.Uncertain {
		out += " (uncertain)"
	}
	return out
}

func agentOthersSuffix(a *models.AgentRef) string {
	if a.Others == 0 {
		return ""
	}
	return fmt.Sprintf(" +%d more (wgo agent status)", a.Others)
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}

	now := time.Now()
	diff := now.Sub(t)

	if diff < time.Minute {
		return "just now"
	}
	if diff < time.Hour {
		minutes := int(diff.Minutes())
		if minutes == 1 {
			return "1 minute ago"
		}
		return fmt.Sprintf("%d minutes ago", minutes)
	}
	if diff < 24*time.Hour {
		hours := int(diff.Hours())
		if hours == 1 {
			return "1 hour ago"
		}
		return fmt.Sprintf("%d hours ago", hours)
	}

	days := int(diff.Hours() / 24)
	if days == 1 {
		return "1 day ago"
	}
	return fmt.Sprintf("%d days ago", days)
}
