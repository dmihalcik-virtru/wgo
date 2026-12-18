package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/jira"
	"github.com/dmihalcik-virtru/wgo/internal/jiracache"
	"github.com/dmihalcik-virtru/wgo/internal/links"
	"github.com/spf13/cobra"
)

type jiraTeamSyncOptions struct {
	parent string
	epic   string
	team   string
	apply  bool
}

func init() {
	jiraCmd := &cobra.Command{Use: "jira", Short: "Jira work item commands (requires twg)"}
	teamCmd := &cobra.Command{Use: "team", Short: "Jira Team Assignment commands"}
	syncCmd := &cobra.Command{
		Use:   "sync",
		Short: "Preview or fill blank Team Assignment values below Jira epics",
		Long: "Preview Team Assignment inheritance from a Jira parent or every epic assigned to a team. " +
			"Only --apply writes to Jira. Explicit child teams are retained and end their subtrees.",
		Args: cobra.NoArgs,
	}
	var opts jiraTeamSyncOptions
	syncCmd.Flags().StringVar(&opts.parent, "parent", "", "Parent work item key to traverse")
	syncCmd.Flags().StringVar(&opts.epic, "epic", "", "Alias for --parent")
	syncCmd.Flags().StringVar(&opts.team, "team", "", "Find all epics with this Team Assignment value")
	syncCmd.Flags().BoolVar(&opts.apply, "apply", false, "Write blank Team Assignment values to Jira")
	syncCmd.RunE = func(cmd *cobra.Command, _ []string) error {
		return runJiraTeamSync(cmd.Context(), opts, jira.NewTeamSyncClient(), cmd.OutOrStdout())
	}
	teamCmd.AddCommand(syncCmd)
	jiraCmd.AddCommand(teamCmd)
	rootCmd.AddCommand(jiraCmd)
}

func runJiraTeamSync(ctx context.Context, opts jiraTeamSyncOptions, client jira.TeamSyncClient, out io.Writer) error {
	nScopes := 0
	for _, value := range []string{opts.parent, opts.epic, opts.team} {
		if strings.TrimSpace(value) != "" {
			nScopes++
		}
	}
	if nScopes != 1 {
		return fmt.Errorf("wgo jira team sync requires exactly one of --parent KEY, --epic KEY, or --team NAME")
	}
	parent := opts.parent
	if opts.epic != "" {
		parent = opts.epic
	}
	if parent != "" && !isJiraTicket(parent) {
		return fmt.Errorf("invalid parent work item key %q; use a Jira key such as DSPX-5729", parent)
	}
	if err := config.Init(); err != nil {
		return err
	}
	site, err := jira.SiteHostContext(ctx)
	if err != nil {
		return jiraTeamSyncError(fmt.Errorf("resolve Jira site: %w", err))
	}
	if site == "" {
		return fmt.Errorf("no Jira site configured; set [jira] site in ~/.wgo/config.toml or run `twg doctor`")
	}
	fieldID, err := resolveTeamSyncField(ctx, client, site, parent)
	if err != nil {
		return jiraTeamSyncError(err)
	}
	scope := jira.TeamSyncScope{Parent: parent, Team: strings.TrimSpace(opts.team), FieldID: fieldID}
	plan, err := jira.PlanTeamSync(ctx, client, scope)
	if err != nil {
		return jiraTeamSyncError(err)
	}
	if opts.apply {
		plan = jira.ApplyTeamSync(ctx, client, scope, plan)
	}
	renderJiraTeamSync(out, site, plan, opts.apply)
	if counts := plan.Counts(); counts.Failed > 0 {
		return fmt.Errorf("wgo jira team sync: %d item(s) failed; see the affected keys above", counts.Failed)
	}
	return nil
}

func resolveTeamSyncField(ctx context.Context, client jira.TeamSyncClient, site, parent string) (string, error) {
	if cfg := config.Get(); cfg != nil {
		configured := strings.TrimSpace(cfg.Jira.Fields.Team)
		if configured != "" {
			if strings.EqualFold(configured, "none") {
				return "", fmt.Errorf("[jira.fields] team = \"none\"; set it to this site's Team Assignment customfield_<id> in ~/.wgo/config.toml")
			}
			if !fieldIDRe.MatchString(configured) {
				return "", fmt.Errorf("[jira.fields] team = %q is invalid; use customfield_<id> in ~/.wgo/config.toml", configured)
			}
			return configured, nil
		}
	}
	cached, fresh := jiracache.ReadFieldsForSite(site, jiracache.FieldsTTL)
	if fresh && cached.TeamAssignmentVerified && fieldIDRe.MatchString(cached.Team) {
		return cached.Team, nil
	}
	seed := parent
	if seed == "" {
		// Discovery requires a work item. Search one epic without using a
		// display-name match to select a potentially different custom field.
		raws, err := jira.SearchIssuesJSONContext(ctx, "issuetype = Epic ORDER BY key ASC", []string{"key"}, 1)
		if err != nil {
			return "", fmt.Errorf("find an epic for Team Assignment field discovery: %w", err)
		}
		if len(raws) == 0 {
			return "", fmt.Errorf("no epic available for Team Assignment field discovery; set [jira.fields] team = \"customfield_<id>\" in ~/.wgo/config.toml")
		}
		var doc struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(raws[0], &doc); err != nil || !isJiraTicket(doc.Key) {
			return "", fmt.Errorf("epic for Team Assignment field discovery has no valid key")
		}
		seed = doc.Key
	}
	metadata, err := client.Metadata(ctx, seed)
	if err != nil {
		return "", fmt.Errorf("discover Team Assignment field from %s: %w; set [jira.fields] team in ~/.wgo/config.toml", seed, err)
	}
	id, err := jira.DiscoverTeamAssignmentFieldID(metadata)
	if err != nil {
		return "", fmt.Errorf("discover Team Assignment field from %s: %w", seed, err)
	}
	// Keep other fields discovered on the same issue in the site cache.
	discovered, err := jira.DiscoverFieldIDs(metadata)
	if err == nil {
		if discovered.StoryPoints != "" {
			cached.StoryPoints = discovered.StoryPoints
		}
		if discovered.Sprint != "" {
			cached.Sprint = discovered.Sprint
		}
		if discovered.EpicLink != "" {
			cached.EpicLink = discovered.EpicLink
		}
	}
	cached.Team = id
	cached.TeamAssignmentVerified = true
	if err := jiracache.WriteFieldsForSite(site, cached); err != nil {
		debugf("jira team sync: cache Team Assignment field: %v", err)
	}
	return id, nil
}

func jiraTeamSyncError(err error) error {
	switch {
	case errors.Is(err, jira.ErrMissingTWG):
		return fmt.Errorf("wgo jira team sync requires twg; install it and run `twg doctor`: %w", err)
	case errors.Is(err, jira.ErrNotLoggedIn):
		return fmt.Errorf("wgo jira team sync needs Jira authentication; run `twg login` or `twg doctor`: %w", err)
	default:
		return err
	}
}

func renderJiraTeamSync(out io.Writer, site string, plan jira.TeamSyncPlan, apply bool) {
	mode := "Preview"
	if apply {
		mode = "Apply"
	}
	fmt.Fprintf(out, "%s: Jira Team Assignment (site %s)\n", mode, site)
	fmt.Fprintln(out, "KEY  PARENT  CURRENT  PROPOSED  ACTION")
	for _, row := range plan.Rows {
		key := links.Link(links.JiraIssueURL(site, row.Key), row.Key, isTerminal())
		parent := "-"
		if row.Parent != "" {
			parent = links.Link(links.JiraIssueURL(site, row.Parent), row.Parent, isTerminal())
		}
		proposed := "-"
		if row.Proposed.Label != "" {
			proposed = row.Proposed.Label
		}
		fmt.Fprintf(out, "%s  %s  %s  %s  %s", key, parent, row.Current.String(), proposed, row.Action)
		if row.Reason != "" {
			fmt.Fprintf(out, ": %s", row.Reason)
		}
		fmt.Fprintln(out)
	}
	counts := plan.Counts()
	if apply {
		fmt.Fprintf(out, "Changed: %d  Unchanged: %d  Skipped: %d  Failed: %d\n", counts.Changed, counts.Unchanged, counts.Skipped, counts.Failed)
	} else {
		fmt.Fprintf(out, "Would set: %d  Already matches: %d  Skipped: %d  Failed: %d\n", counts.WouldSet, counts.Unchanged, counts.Skipped, counts.Failed)
		fmt.Fprintln(out, "Run with --apply to write blank Team Assignment values.")
	}
}
