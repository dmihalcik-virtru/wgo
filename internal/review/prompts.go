package review

import (
	"embed"
	"fmt"
	"path/filepath"
	"strings"
)

//go:embed prompts/*.md
var promptFS embed.FS

// PromptStage describes one embedded harness-agnostic review prompt.
type PromptStage struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	OutputPath  string `json:"output_path,omitempty"`
	file        string
}

var promptStages = []PromptStage{
	{
		Name:        "workflow",
		Description: "End-to-end harness-agnostic orchestration guide (collect → slice → map → lenses → reduce → audit)",
		OutputPath:  "~/.wgo/reviews/<label>.md",
		file:        "prompts/workflow.md",
	},
	{
		Name:        "rubric",
		Description: "Shared evidence, outcome, complexity, theme, tier, and 1-10 rating rules",
		file:        "prompts/rubric.md",
	},
	{
		Name:        "slice-analyst",
		Description: "Map stage: turn 1-3 slices into structured cards with themes, stories, and adjusted bands",
		OutputPath:  "<run>/cards/<slice-id>.json",
		file:        "prompts/slice-analyst.md",
	},
	{
		Name:        "collaboration-lens",
		Description: "Lens stage: analyze partners, cross-team reach, reciprocity, and notable reviews",
		OutputPath:  "<run>/lenses/collaboration.json",
		file:        "prompts/collaboration-lens.md",
	},
	{
		Name:        "impact-lens",
		Description: "Lens stage: assess delivery, quality, leverage, top 10 items, and complexity × effectiveness matrix",
		OutputPath:  "<run>/lenses/impact.json",
		file:        "prompts/impact-lens.md",
	},
	{
		Name:        "gap-hunter",
		Description: "Completeness stage: surface source errors, quiet months, link gaps, and optional Confluence docs",
		OutputPath:  "<run>/lenses/gaps.json",
		file:        "prompts/gap-hunter.md",
	},
	{
		Name:        "deep-dive",
		Description: "Focus stage: write a 600-900 word narrative from a focus slice and primary PR/Jira/spec sources",
		OutputPath:  "<run>/deep-dives/<slug>.md",
		file:        "prompts/deep-dive.md",
	},
	{
		Name:        "evidence-auditor",
		Description: "Audit stage: verify every number, URL, and causal claim in draft.md against the run ledger",
		OutputPath:  "<run>/lenses/audit.json",
		file:        "prompts/evidence-auditor.md",
	},
}

// PromptStages returns the catalog of embedded review prompts in workflow order.
func PromptStages() []PromptStage {
	out := make([]PromptStage, len(promptStages))
	copy(out, promptStages)
	return out
}

// RenderPrompt returns the Markdown body for stage (defaulting to "workflow"
// when empty). When runDir is non-empty, a resolved Run Context header with
// concrete paths is prepended so any harness can hand the output straight to
// a worker or subagent.
func RenderPrompt(stage, runDir string) (string, error) {
	name := strings.TrimSpace(strings.ToLower(stage))
	if name == "" {
		name = "workflow"
	}
	var match *PromptStage
	for i := range promptStages {
		if promptStages[i].Name == name {
			match = &promptStages[i]
			break
		}
	}
	if match == nil {
		names := make([]string, len(promptStages))
		for i, s := range promptStages {
			names[i] = s.Name
		}
		return "", fmt.Errorf("unknown prompt stage %q; available stages: %s", stage, strings.Join(names, ", "))
	}
	raw, err := promptFS.ReadFile(match.file)
	if err != nil {
		return "", fmt.Errorf("read embedded prompt %s: %w", match.Name, err)
	}
	body := string(raw)
	if runDir == "" {
		return body, nil
	}
	absRun := runDir
	if a, err := filepath.Abs(runDir); err == nil {
		absRun = a
	}
	label := filepath.Base(absRun)
	var b strings.Builder
	b.WriteString("## Run context\n\n")
	fmt.Fprintf(&b, "- `RUN`: `%s`\n", absRun)
	fmt.Fprintf(&b, "- `LABEL`: `%s`\n", label)
	fmt.Fprintf(&b, "- `INDEX`: `%s`\n", filepath.Join(absRun, "slices", "index.json"))
	fmt.Fprintf(&b, "- `STATS`: `%s`\n", filepath.Join(absRun, "stats.json"))
	fmt.Fprintf(&b, "- `COVERAGE`: `%s`\n", filepath.Join(absRun, "coverage.json"))
	fmt.Fprintf(&b, "- `PEOPLE`: `%s`\n", filepath.Join(absRun, "people.json"))
	b.WriteString("- `RUBRIC`: run `wgo review prompt rubric`\n\n---\n\n")
	b.WriteString(body)
	return b.String(), nil
}
