package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/discovery"
	gh "github.com/dmihalcik-virtru/wgo/internal/github"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/links"
	"github.com/dmihalcik-virtru/wgo/internal/plan"
	"github.com/dmihalcik-virtru/wgo/internal/status"
	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/dmihalcik-virtru/wgo/models"
	"github.com/spf13/cobra"
)

var (
	statusSince     string
	statusFilter    string
	statusSort      string
	statusWatch     bool
	statusInterval  int
	statusVerbose   bool
	statusJSON      bool
	statusCSV       bool
	statusGo        int
	statusOpen      int
	statusStale     int
	statusExitCode  bool
	statusNoSpecCol bool
)

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show development activity across all repositories",
	Long: `Shows a dashboard of all discovered repositories with their current
branch, status, recent commits, and activity. Supports filtering, sorting,
watch mode, and machine-readable output.

Examples:
  wgo status                      # All repos, sorted by recent activity
  wgo status --since today        # What did I work on today?
  wgo status --since 1h           # Activity in the last hour
  wgo status --filter modified    # Only repos with uncommitted changes
  wgo status --sort lines         # Sort by most lines changed
  wgo status --watch              # Auto-refresh like top
  wgo status --json               # Machine-readable output
  wgo status --go 3               # Print path of row #3 (for cd integration)
  wgo status --open 3             # Open row #3's PR in browser`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runStatus()
	},
}

func init() {
	rootCmd.AddCommand(statusCmd)

	statusCmd.Flags().StringVar(&statusSince, "since", "", "Time filter: 1h, today, yesterday, 3d, 1w")
	statusCmd.Flags().StringVarP(&statusFilter, "filter", "f", "", "State filter: modified, clean, stale, staged, conflict, dirty, unpushed, behind, diverged")
	statusCmd.Flags().StringVarP(&statusSort, "sort", "s", "", "Sort: engagement, activity, name, status, changes, commits, lines")
	statusCmd.Flags().BoolVarP(&statusWatch, "watch", "w", false, "Auto-refresh mode")
	statusCmd.Flags().IntVarP(&statusInterval, "interval", "i", 0, "Refresh interval in seconds (default from config)")
	statusCmd.Flags().BoolVarP(&statusVerbose, "verbose", "v", false, "Show extra columns (lines, why, path)")
	statusCmd.Flags().BoolVar(&statusJSON, "json", false, "JSON output")
	statusCmd.Flags().BoolVar(&statusCSV, "csv", false, "CSV output")
	statusCmd.Flags().IntVar(&statusGo, "go", 0, "Print path of row N (for cd integration)")
	statusCmd.Flags().IntVar(&statusOpen, "open", 0, "Open row N's PR in browser, or path in file manager")
	statusCmd.Flags().IntVar(&statusStale, "stale-days", 0, "Days of inactivity before marking stale (default from config)")
	statusCmd.Flags().BoolVar(&statusExitCode, "exit-code", false, "Exit 1 if any dirty repos are found")
	statusCmd.Flags().BoolVar(&statusNoSpecCol, "no-spec-column", false, "Hide the Spec column")
}

func runStatus() error {
	// Initialize config
	if err := config.Init(); err != nil {
		return fmt.Errorf("failed to initialize config: %w", err)
	}
	cfg := config.Get()

	// Apply config defaults for unset flags
	sortBy := statusSort
	if sortBy == "" {
		sortBy = cfg.Status.DefaultSort
	}
	if sortBy == "" {
		sortBy = "engagement"
	}

	staleDays := statusStale
	if staleDays == 0 {
		staleDays = cfg.Status.StaleDays
	}
	if staleDays == 0 {
		staleDays = 14
	}

	interval := statusInterval
	if interval == 0 {
		interval = cfg.Status.RefreshInterval
	}
	if interval == 0 {
		interval = 5
	}

	// Parse --since
	var since time.Time
	if statusSince != "" {
		var err error
		since, err = status.ParseSince(statusSince)
		if err != nil {
			return fmt.Errorf("invalid --since value: %w", err)
		}
	}

	// Discover repos
	d := discovery.FromConfig(cfg)
	repos, err := d.DiscoverAll()
	if err != nil {
		return fmt.Errorf("failed to discover repositories: %w", err)
	}

	if len(repos) == 0 {
		fmt.Fprintln(os.Stderr, "No repositories discovered. Check your config: ~/.wgo/config.toml")
		return nil
	}

	// Load plan and state
	s, err := store.New()
	if err != nil {
		return fmt.Errorf("failed to create store: %w", err)
	}

	planContent, _ := s.LoadPlan()
	p, _ := plan.Parse(planContent)
	state, _ := s.LoadState()

	// Build collector
	jjc := jj.NewCLI()
	staleThreshold := time.Duration(staleDays) * 24 * time.Hour

	collectorOpts := []status.CollectorOption{
		status.WithStaleThreshold(staleThreshold),
	}
	if !since.IsZero() {
		collectorOpts = append(collectorOpts, status.WithSince(since))
	}

	collector := status.NewCollector(jjc, p, state, collectorOpts...)

	// Watch mode
	if statusWatch {
		return runWatchMode(collector, repos, since, sortBy, interval)
	}

	// Single run
	ctx := context.Background()
	activities := collector.CollectAll(ctx, repos)
	activities = status.FilterActivities(activities, statusFilter, since)
	status.SortActivities(activities, sortBy)
	activities = status.GroupWorktrees(activities)

	// --go: print path and exit
	if statusGo > 0 {
		return handleGo(activities, statusGo)
	}

	// --open: open PR or path
	if statusOpen > 0 {
		return handleOpen(activities, statusOpen)
	}

	// Check for dirty repos (for --exit-code)
	hasDirty := false
	if statusExitCode {
		for _, a := range activities {
			if a.State != models.StateClean && a.State != models.StateStale {
				hasDirty = true
				break
			}
		}
	}

	// Determine spec column visibility.
	showSpec := cfg.Status.ShowSpecColumn && !statusNoSpecCol

	// Render
	var renderErr error
	if statusJSON {
		renderErr = status.RenderJSON(os.Stdout, activities)
	} else if statusCSV {
		renderErr = status.RenderCSV(os.Stdout, activities, statusVerbose)
	} else if !isTerminal() && statusGo == 0 && statusOpen == 0 {
		// Pipe-aware: print one path per line when stdout is not a terminal.
		for _, a := range activities {
			fmt.Println(a.Path)
		}
	} else {
		status.RenderTableWithSpec(os.Stdout, activities, statusVerbose, showSpec, true)
	}

	if renderErr != nil {
		return renderErr
	}
	if hasDirty {
		os.Exit(1)
	}
	return nil
}

func runWatchMode(collector *status.Collector, repos []discovery.DiscoveredRepo, since time.Time, sortBy string, interval int) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	ticker := time.NewTicker(time.Duration(interval) * time.Second)
	defer ticker.Stop()

	// Initial render
	renderWatch(ctx, collector, repos, since, sortBy)

	for {
		select {
		case <-ctx.Done():
			fmt.Println("\n[Stopped]")
			return nil
		case <-ticker.C:
			renderWatch(ctx, collector, repos, since, sortBy)
		}
	}
}

func renderWatch(ctx context.Context, collector *status.Collector, repos []discovery.DiscoveredRepo, since time.Time, sortBy string) {
	// Clear screen
	fmt.Print("\033[2J\033[H")

	activities := collector.CollectAll(ctx, repos)
	activities = status.FilterActivities(activities, statusFilter, since)
	status.SortActivities(activities, sortBy)
	activities = status.GroupWorktrees(activities)

	cfg := config.Get()
	showSpec := cfg.Status.ShowSpecColumn && !statusNoSpecCol

	status.RenderWatchHeader(os.Stdout, activities, statusSince, sortBy)
	status.RenderTableWithSpec(os.Stdout, activities, statusVerbose, showSpec, true)

	fmt.Println("\n[Press Ctrl+C to exit]")
}

func handleGo(activities []models.RepoActivity, row int) error {
	if row < 1 || row > len(activities) {
		return fmt.Errorf("row %d out of range (1-%d)", row, len(activities))
	}
	fmt.Print(activities[row-1].Path)
	return nil
}

func handleOpen(activities []models.RepoActivity, row int) error {
	if row < 1 || row > len(activities) {
		return fmt.Errorf("row %d out of range (1-%d)", row, len(activities))
	}

	a := activities[row-1]
	// Prefer the PR URL the collector already resolved; otherwise look it up
	// fresh via the GitHub HTTP client. Falls back to opening the workspace
	// path in the OS file manager if no PR exists.
	if a.PRURL != "" {
		return links.OpenInBrowser(a.PRURL)
	}
	if a.Branch != "" {
		ghClient := gh.NewClient()
		if ghClient.Available() {
			if pr, _ := ghClient.GetPRStatus(a.Path, a.Branch); pr != nil && pr.URL != "" {
				return links.OpenInBrowser(pr.URL)
			}
		}
	}
	return links.OpenInBrowser("file://" + a.Path)
}
