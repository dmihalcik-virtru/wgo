package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/review"
	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/spf13/cobra"
)

var (
	reviewCollectPeriod       string
	reviewCollectSince        string
	reviewCollectUntil        string
	reviewCollectLabel        string
	reviewCollectSources      string
	reviewCollectRefresh      bool
	reviewCollectSPField      string
	reviewCollectSprintField  string
	reviewCollectJiraWorkers  int
	reviewCollectJiraProjects string
	reviewCollectBotPatterns  []string
)

var reviewCollectCmd = &cobra.Command{
	Use:   "collect",
	Short: "Collect GitHub, Jira, and local contributions into a review run",
	Long: `Collect a developer's GitHub, Jira, team, release, and local repository
contributions for a time period into ~/.wgo/cache/review/runs/<label>/.

Read-only: talks directly to GitHub via GITHUB_TOKEN (or 'gh auth token'),
reads Jira through 'twg' when available, and reads local jj workspaces in
process. Closed calendar months are cached under ~/.wgo/cache/review/raw/
so subsequent runs only fetch the current month.

Prints a JSON summary (run_dir, counts, errors, truncation, unenriched) to
stdout and progress lines to stderr.

Examples:
  wgo review collect                                 # current year to date
  wgo review collect --period 2026-H1                # first half of 2026
  wgo review collect --period 2026-Q3 --refresh      # bypass all caches
  wgo review collect --since 2026-01-01 --until 2026-03-31 --sources github,local`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return runReviewCollect(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), reviewCollectOpts{
			Period:       reviewCollectPeriod,
			Since:        reviewCollectSince,
			Until:        reviewCollectUntil,
			Label:        reviewCollectLabel,
			Sources:      reviewCollectSources,
			Refresh:      reviewCollectRefresh,
			SPField:      reviewCollectSPField,
			SprintField:  reviewCollectSprintField,
			JiraWorkers:  reviewCollectJiraWorkers,
			JiraProjects: reviewCollectJiraProjects,
			BotPatterns:  reviewCollectBotPatterns,
		})
	},
}

func init() {
	reviewCmd.AddCommand(reviewCollectCmd)
	f := reviewCollectCmd.Flags()
	f.StringVar(&reviewCollectPeriod, "period", "", "period spec: YYYY | YYYY-H1 | YYYY-Q3 | A..B (default: current year)")
	f.StringVar(&reviewCollectSince, "since", "", "start date (YYYY-MM-DD); alternative to --period")
	f.StringVar(&reviewCollectUntil, "until", "", "end date (YYYY-MM-DD, default: today)")
	f.StringVar(&reviewCollectLabel, "label", "", "run directory name (default: derived from --period or SINCE_UNTIL)")
	f.StringVar(&reviewCollectSources, "sources", "github,jira,teams,releases,local", "comma-separated sources: github,jira,teams,releases,local")
	f.BoolVar(&reviewCollectRefresh, "refresh", false, "ignore every cache: month searches, PR details, Jira issues, teams")
	f.StringVar(&reviewCollectSPField, "sp-field", "", "Jira story points field ID (default: [jira.fields] story_points or auto-discovered)")
	f.StringVar(&reviewCollectSprintField, "sprint-field", "", "Jira sprint field ID (default: [jira.fields] sprint or auto-discovered)")
	f.IntVar(&reviewCollectJiraWorkers, "jira-workers", 8, "concurrent Jira bulk-get workers")
	f.StringVar(&reviewCollectJiraProjects, "jira-projects", "", "extra comma-separated Jira project keys to recognize in PRs and commits")
	f.StringArrayVar(&reviewCollectBotPatterns, "bot-pattern", nil, "additional case-insensitive regex matching bot logins (repeatable)")
}

type reviewCollectOpts struct {
	Period       string
	Since        string
	Until        string
	Label        string
	Sources      string
	Refresh      bool
	SPField      string
	SprintField  string
	JiraWorkers  int
	JiraProjects string
	BotPatterns  []string
	// Overridable in tests.
	Now         func() time.Time
	SearchPause *time.Duration
	GitHub      review.GitHubAPI
	Jira        review.JiraAPI
	Local       review.LocalAPI
}

func runReviewCollect(ctx context.Context, w, errW io.Writer, opts reviewCollectOpts) error {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	today := nowFn().UTC()

	var since, until time.Time
	var defaultLabel string
	var err error

	switch {
	case opts.Period != "" && opts.Since != "":
		return fmt.Errorf("pass either --period or --since, not both")
	case opts.Period != "":
		since, until, defaultLabel, err = review.ParsePeriod(opts.Period, today)
		if err != nil {
			return err
		}
	case opts.Since != "":
		since, err = review.ParseDate(opts.Since)
		if err != nil {
			return fmt.Errorf("--since: %w", err)
		}
		if opts.Until != "" {
			until, err = review.ParseDate(opts.Until)
			if err != nil {
				return fmt.Errorf("--until: %w", err)
			}
		} else {
			until = time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
		}
		if since.After(until) {
			return fmt.Errorf("period starts %s, after %s", since.Format("2006-01-02"), until.Format("2006-01-02"))
		}
		defaultLabel = fmt.Sprintf("%s_%s", since.Format("2006-01-02"), until.Format("2006-01-02"))
	default:
		since, until, defaultLabel, err = review.ParsePeriod(fmt.Sprintf("%04d", today.Year()), today)
		if err != nil {
			return err
		}
	}

	sources, err := review.ParseSources(opts.Sources)
	if err != nil {
		return err
	}

	bots, err := reviewBotMatcherFromConfig(opts.BotPatterns)
	if err != nil {
		return err
	}

	spField, sprintField := opts.SPField, opts.SprintField
	var jiraProjects []string
	if cfg := config.Get(); cfg != nil {
		if spField == "" && cfg.Jira.Fields.StoryPoints != "" && cfg.Jira.Fields.StoryPoints != "none" {
			spField = cfg.Jira.Fields.StoryPoints
		}
		if sprintField == "" && cfg.Jira.Fields.Sprint != "" && cfg.Jira.Fields.Sprint != "none" {
			sprintField = cfg.Jira.Fields.Sprint
		}
		jiraProjects = append(jiraProjects, cfg.Review.JiraProjects...)
	}
	for _, p := range strings.Split(opts.JiraProjects, ",") {
		if p = strings.TrimSpace(p); p != "" {
			jiraProjects = append(jiraProjects, p)
		}
	}

	st, err := store.New()
	if err != nil {
		return err
	}
	label := opts.Label
	if label == "" {
		label = defaultLabel
	}

	res, err := review.Collect(ctx, review.CollectOptions{
		CacheDir:     review.CacheDir(st.BaseDir()),
		Since:        since,
		Until:        until,
		Label:        label,
		Sources:      sources,
		Refresh:      opts.Refresh,
		SPField:      spField,
		SprintField:  sprintField,
		JiraWorkers:  opts.JiraWorkers,
		JiraProjects: jiraProjects,
		Bots:         bots,
		Now:          nowFn,
		SearchPause:  opts.SearchPause,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(errW, format+"\n", args...)
		},
		GitHub: opts.GitHub,
		Jira:   opts.Jira,
		Local:  opts.Local,
	})
	if err != nil {
		return err
	}

	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	return enc.Encode(res)
}
