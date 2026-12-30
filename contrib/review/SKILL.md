---
name: wgo-review
description: Review a developer's GitHub, Jira, and local contributions over a period (year, half, quarter, or date range) using `wgo review` and write an evidence-backed report grouped by theme, effectiveness, collaboration, and complexity. Use when asked for a self-review, performance review, brag doc, or period summary ("what did I do in 2026 / H1 / Q3").
---

# Contribution Review (`wgo review`)

This skill is a thin, harness-agnostic adapter around the self-contained `wgo review` CLI. All data collection, slicing, caching, scoring, and stage prompts live inside the `wgo` binary — no repository checkout or Python scripts are required.

## Execution

1. Fetch the canonical orchestration workflow from the installed `wgo` binary:
   ```bash
   wgo review prompt workflow
   ```
2. Follow the workflow for the requested scope and report destination:
   - **Collect:** `wgo review collect --period <P> [--refresh] [--jira-projects X,Y]`
   - **Slice:** `wgo review slice <RUN>` (or `wgo review slice <RUN> --focus "<terms>"`)
   - **Analyze:** fetch each stage prompt via `wgo review prompt <stage> --run <RUN>` (`slice-analyst`, `gap-hunter`, `collaboration-lens`, `impact-lens`, `deep-dive`, `evidence-auditor`) and `wgo review prompt rubric`.
     - If your harness supports parallel subagents (e.g., OpenCode `subagent`, Antigravity subagents, Claude Code `Agent`), fan out uncached slice batches in parallel (up to 12 workers).
     - Otherwise, run each stage sequentially and write the same JSON artifacts to `<RUN>/cards/` and `<RUN>/lenses/`.
   - **Reduce & Audit:** draft `<RUN>/draft.md`, audit with `evidence-auditor`, apply cuts/rewrites, and write the final report to the requested path, or `~/.wgo/reviews/<LABEL>.md` by default.
   - **Visualize (optional):** `wgo review graph <LABEL> --format html` (writes `~/.wgo/reviews/<LABEL>.graph.html`).

## Guardrails

- **Read-only** everywhere except `~/.wgo/cache/review`, `~/.wgo/reviews`, and user-requested output paths.
- **Cite item-level claims** with ledger URLs (except Confluence pages listed in `lenses/gaps.json` under Data caveats). Verify aggregate claims against run data such as `stats.json`.
- **Keep orchestrator context small** — read only `slices/index.json`, `stats.json`, `lenses/*.json`, and targeted fields from `cards/*.json`.
