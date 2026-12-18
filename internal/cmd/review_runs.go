package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/dmihalcik-virtru/wgo/internal/review"
	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/spf13/cobra"
)

var reviewRunsJSON bool

var reviewRunsCmd = &cobra.Command{
	Use:     "runs",
	Aliases: []string{"ls"},
	Short:   "List available review runs",
	Long: `List collected review runs under ~/.wgo/cache/review/runs/, sorted newest-first,
with period dates, PR/review/slice/card counts, and report status.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return runReviewRuns(cmd.OutOrStdout(), reviewRunsJSON)
	},
}

func init() {
	reviewCmd.AddCommand(reviewRunsCmd)
	reviewRunsCmd.Flags().BoolVar(&reviewRunsJSON, "json", false, "emit runs as JSON")
}

func runReviewRuns(w io.Writer, asJSON bool) error {
	st, err := store.New()
	if err != nil {
		return err
	}
	runs, err := review.ListRuns(st.BaseDir())
	if err != nil {
		return err
	}
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(runs)
	}
	if len(runs) == 0 {
		fmt.Fprintln(w, "No review runs found. Run `wgo review collect` to create one.")
		return nil
	}
	fmt.Fprintf(w, "%-24s %-23s %4s %4s %6s %5s %6s  %s\n",
		"LABEL", "PERIOD", "PRS", "REVS", "SLICES", "CARDS", "REPORT", "MODIFIED")
	fmt.Fprintln(w, strings.Repeat("-", 96))
	for _, r := range runs {
		period := "—"
		if len(r.Period) == 2 {
			period = r.Period[0] + ".." + r.Period[1]
		}
		rep := "no"
		if r.ReportPath != "" {
			rep = "yes"
		}
		fmt.Fprintf(w, "%-24s %-23s %4d %4d %6d %5d %6s  %s\n",
			r.Label, period, r.PRsAuthored, r.ReviewsGiven, r.Slices, r.Cards, rep,
			r.ModifiedAt.Local().Format("2006-01-02 15:04"))
	}
	return nil
}
