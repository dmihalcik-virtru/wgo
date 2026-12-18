package cmd

import (
	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/review"
	"github.com/spf13/cobra"
)

// reviewCmd groups the tools that work on year-in-review run directories.
var reviewCmd = &cobra.Command{
	Use:   "review",
	Short: "Collect, slice, explore, and prompt year-in-review runs",
	Long: `Self-contained tools for collecting, slicing, inspecting, and visualizing
contribution reviews across GitHub, Jira, and local workspaces.

Runs are stored under ~/.wgo/cache/review/runs/<label>/ and work with any AI
coding harness (Claude Code, OpenCode, Codex, Antigravity) or directly from
the CLI.`,
}

func init() {
	rootCmd.AddCommand(reviewCmd)
}

// reviewBotMatcherFromConfig compiles the [review] bot matcher from config.toml
// (best-effort init so a missing config uses built-in defaults) plus any extra
// CLI --bot-pattern regexes.
func reviewBotMatcherFromConfig(cliExtra []string) (*review.BotMatcher, error) {
	var base, extra []string
	if err := config.Init(); err == nil {
		if cfg := config.Get(); cfg != nil {
			base = cfg.Review.BotLogins
			extra = append(extra, cfg.Review.ExtraBotLogins...)
		}
	}
	extra = append(extra, cliExtra...)
	return review.CompileBotMatcher(base, extra)
}
