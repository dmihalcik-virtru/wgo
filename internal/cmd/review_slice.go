package cmd

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/dmihalcik-virtru/wgo/internal/review"
	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/spf13/cobra"
)

var (
	reviewSliceFocus        string
	reviewSliceFocusLimit   int
	reviewSliceNoReuseCards bool
	reviewSliceBotPatterns  []string
)

var reviewSliceCmd = &cobra.Command{
	Use:   "slice [label|path]",
	Short: "Group a collected review ledger into work items, slices, digests, and stats",
	Long: `Group a collected review run's ledger.jsonl into work items and analyst-sized
slices (slices/*.json, slices/index.json), per-org review digests
(reviews/<org>.json), and headline stats (stats.json).

With --focus, writes slices/focus-<slug>.json containing work items matching
any comma-separated search term, ranked by matches then complexity.

By default, unchanged slice cards (cards/<id>.json with a matching hash) are
copied from earlier runs of the same period and marked card_cached: true in
slices/index.json. Use --no-reuse-cards to disable carry-over.

With no argument, uses the most recently modified run under
~/.wgo/cache/review/runs/.

Examples:
  wgo review slice
  wgo review slice 2026-H1
  wgo review slice 2026-H1 --focus "post-quantum, pqc, ml-kem, kem"`,
	Args:         cobra.MaximumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := reviewSliceOpts{
			Focus:        reviewSliceFocus,
			FocusLimit:   reviewSliceFocusLimit,
			NoReuseCards: reviewSliceNoReuseCards,
			BotPatterns:  reviewSliceBotPatterns,
		}
		if len(args) == 1 {
			opts.Arg = args[0]
		}
		return runReviewSlice(cmd.OutOrStdout(), cmd.ErrOrStderr(), opts)
	},
}

func init() {
	reviewCmd.AddCommand(reviewSliceCmd)
	f := reviewSliceCmd.Flags()
	f.StringVar(&reviewSliceFocus, "focus", "", "comma-separated terms to build a deep-dive focus slice")
	f.IntVar(&reviewSliceFocusLimit, "focus-limit", 15, "maximum full work items included in focus deep[]")
	f.BoolVar(&reviewSliceNoReuseCards, "no-reuse-cards", false, "do not copy matching-hash cards from earlier runs of the same period")
	f.StringArrayVar(&reviewSliceBotPatterns, "bot-pattern", nil, "additional case-insensitive regex matching bot logins (repeatable)")
}

type reviewSliceOpts struct {
	Arg          string
	Focus        string
	FocusLimit   int
	NoReuseCards bool
	BotPatterns  []string
}

func runReviewSlice(w, errW io.Writer, opts reviewSliceOpts) error {
	st, err := store.New()
	if err != nil {
		return err
	}
	dir, err := review.Resolve(st.BaseDir(), opts.Arg)
	if err != nil {
		return err
	}
	if opts.Arg == "" {
		fmt.Fprintf(errW, "using run %s\n", dir)
	}

	bots, err := reviewBotMatcherFromConfig(opts.BotPatterns)
	if err != nil {
		return err
	}

	res, err := review.SliceRun(review.SliceOptions{
		RunDir:     dir,
		Focus:      opts.Focus,
		FocusLimit: opts.FocusLimit,
		ReuseCards: !opts.NoReuseCards,
		Bots:       bots,
		Warnf: func(format string, args ...any) {
			fmt.Fprintf(errW, format+"\n", args...)
		},
	})
	if err != nil {
		return err
	}

	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	if err := enc.Encode(res); err != nil {
		return err
	}

	for _, e := range res.Entries {
		cachedMark := ""
		if e.CardCached {
			cachedMark = "  [cached]"
		}
		fmt.Fprintf(errW, "  %-48s %3d items  %3d PRs  %3d jira  w=%d%s\n",
			e.ID, e.Summary.Items, e.Summary.PRs, e.Summary.Jira, e.Summary.Weight, cachedMark)
	}
	return nil
}
