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
	reviewPromptList bool
	reviewPromptRun  string
	reviewPromptJSON bool
)

var reviewPromptCmd = &cobra.Command{
	Use:   "prompt [stage]",
	Short: "Print harness-agnostic prompts and rubric for AI-assisted review analysis",
	Long: `Print the canonical, harness-agnostic workflow guide, scoring rubric, or
analysis stage prompt embedded in wgo.

Works with any AI coding harness (OpenCode, Antigravity, Claude Code, Codex,
or manual workflows) without requiring .claude/ files or a wgo repo checkout.

Available stages (default: workflow):
  workflow            End-to-end orchestration guide
  rubric              Shared scoring, outcome, complexity, theme & tier rules
  slice-analyst       Map stage: analyze 1-3 slices -> cards/<id>.json
  collaboration-lens  Lens stage: collaboration -> lenses/collaboration.json
  impact-lens         Lens stage: effectiveness -> lenses/impact.json
  gap-hunter          Completeness audit -> lenses/gaps.json
  deep-dive           Focus narrative -> deep-dives/<slug>.md
  evidence-auditor    Adversarial claim verification -> lenses/audit.json

Examples:
  wgo review prompt                              # full workflow guide
  wgo review prompt --list                       # list all stages
  wgo review prompt rubric                       # scoring & evidence rubric
  wgo review prompt slice-analyst --run 2026-H1  # stage prompt with resolved run paths`,
	Args:         cobra.MaximumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		stage := ""
		if len(args) == 1 {
			stage = args[0]
		}
		return runReviewPrompt(cmd.OutOrStdout(), reviewPromptOpts{
			Stage: stage,
			List:  reviewPromptList,
			Run:   reviewPromptRun,
			JSON:  reviewPromptJSON,
		})
	},
}

func init() {
	reviewCmd.AddCommand(reviewPromptCmd)
	f := reviewPromptCmd.Flags()
	f.BoolVar(&reviewPromptList, "list", false, "list available prompt stages")
	f.StringVar(&reviewPromptRun, "run", "", "prepend resolved paths for this run label or directory (use 'latest' for newest run)")
	f.BoolVar(&reviewPromptJSON, "json", false, "emit JSON instead of Markdown / table")
}

type reviewPromptOpts struct {
	Stage string
	List  bool
	Run   string
	JSON  bool
}

func runReviewPrompt(w io.Writer, opts reviewPromptOpts) error {
	if opts.List {
		stages := review.PromptStages()
		if opts.JSON {
			enc := json.NewEncoder(w)
			enc.SetIndent("", "  ")
			return enc.Encode(stages)
		}
		for _, s := range stages {
			fmt.Fprintf(w, "%-20s %s\n", s.Name, s.Description)
		}
		return nil
	}

	runDir := ""
	if opts.Run != "" {
		st, err := store.New()
		if err != nil {
			return err
		}
		arg := opts.Run
		if arg == "latest" {
			arg = ""
		}
		dir, err := review.Resolve(st.BaseDir(), arg)
		if err != nil {
			return err
		}
		runDir = dir
	}

	body, err := review.RenderPrompt(opts.Stage, runDir)
	if err != nil {
		return err
	}
	if opts.JSON {
		stage := opts.Stage
		if stage == "" {
			stage = "workflow"
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Stage  string `json:"stage"`
			RunDir string `json:"run_dir,omitempty"`
			Prompt string `json:"prompt"`
		}{Stage: stage, RunDir: runDir, Prompt: body})
	}
	_, err = io.WriteString(w, body)
	return err
}
