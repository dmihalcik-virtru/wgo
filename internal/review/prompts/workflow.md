# Contribution Review Workflow (`wgo review`)

This workflow reviews a developer's GitHub, Jira, and local repository contributions over a period and produces an evidence-backed report. It is harness-agnostic:

- **`wgo review` CLI commands** handle all mechanical work: fetching, caching, joining, complexity scoring, slicing, card-cache carry-over, and influence graphs.
- **Subagents (or sequential passes)** make the judgement calls, each reading only a small file.
- **The orchestrator** reads only indexes, summaries, and stage outputs — never the raw `ledger.jsonl`.

## 0. Parse parameters

| Parameter | Values | Default |
|---|---|---|
| Period | `YYYY`, `YYYY-H1`/`H2`, `YYYY-Q1`–`Q4`, or `A..B` | current year (`wgo review collect` clamps to today) |
| Aspects | `themes`, `collab`, `impact`, `complexity`, `gaps`, `all` | `all` |
| `focus:<text>` | deep-dive on one theme, feature, repo, epic, or lens | none |
| `sequential` | run stages one at a time instead of parallel subagents | parallel (if harness supports subagents) |
| `refresh` | bypass all caches (months, GraphQL PR details, Jira, teams) | use caches |

With `focus:` and no other aspects, run only Collect → Slice (if needed) → Focus path (§4b) → Audit (§6).

## 1. Collect (no LLM)

```bash
wgo review collect --period <P> [--refresh] [--jira-projects X,Y]
```

- Prints JSON with `run_dir`, `counts`, `errors`, `truncation`, and `unenriched` to stdout; progress goes to stderr.
- Save `run_dir` as `<RUN>` and its basename as `<LABEL>`.
- Closed calendar months are cached under `~/.wgo/cache/review/raw/`, so later runs only fetch the current month.
- First full-year runs can take a few minutes due to GitHub's 30 req/min search limit; run in the background if the period is longer than a quarter.
- **If `errors` or `unenriched` is above 0**, inspect `errors` in `<RUN>/coverage.json` (`jq .errors <RUN>/coverage.json`) and ask the user whether to fix and re-run or continue:
  - GitHub auth / team scope: `gh auth status`, `gh auth refresh -s read:org`, or set `GITHUB_TOKEN`
  - Jira auth: `twg login` / `twg doctor`
  - Skip Jira: `--sources github,teams,releases,local`

## 2. Slice (no LLM)

```bash
wgo review slice <RUN>
```

- Writes `<RUN>/slices/*.json`, `<RUN>/slices/index.json`, `<RUN>/reviews/<org>.json`, and `<RUN>/stats.json`.
- Automatically copies unchanged `cards/<id>.json` from earlier runs of the same period and marks `"card_cached": true` in `slices/index.json`.
- Read **only** `slices/index.json` and `stats.json`. Present a compact table (slice id, items, PRs, Jira issues, weight, cached) plus a one-line headline from `stats.json`.
- Note any non-zero `data_errors`, `truncated`, `unenriched_prs`, or `failed_months` underneath as undercounts.
- If `coverage.json` `dropped_ticket_prefixes` contains real Jira projects, offer to re-run step 1 with `--jira-projects` (or configure `[review] jira_projects` in `~/.wgo/config.toml`).

## 3. Select stages

Fetch each stage's prompt from `wgo` itself via `wgo review prompt <stage> --run <RUN>` (and `wgo review prompt rubric`).

| Stage | Prompt command | When to run |
|---|---|---|
| `slice-analyst` | `wgo review prompt slice-analyst --run <RUN>` | always, unless aspects are only `collab` or `gaps` |
| `gap-hunter` | `wgo review prompt gap-hunter --run <RUN>` | always (lightweight) |
| `collaboration-lens` | `wgo review prompt collaboration-lens --run <RUN>` | aspects include `collab`/`all` and `stats.collaborators >= 5` |
| `impact-lens` | `wgo review prompt impact-lens --run <RUN>` | aspects include `impact`/`complexity`/`all`; needs cards |
| `evidence-auditor` | `wgo review prompt evidence-auditor --run <RUN>` | whenever a report or deep-dive is drafted |
| `deep-dive` | `wgo review prompt deep-dive --run <RUN>` | `focus:` given, or offered afterwards for the top 2 themes |

**Card cache.** Skip every slice in `slices/index.json` where `card_cached` is `true` — its card in `<RUN>/cards/<id>.json` already matches the current slice hash.

**Batching.** Keep to **12 or fewer slice-analyst workers** total. Give the heaviest slices their own worker; batch light slices 2–3 per worker, keeping each batch under ~150KB of slice JSON combined.

## 4a. Map, then lenses

If your harness supports subagents (e.g., OpenCode `subagent`, Antigravity subagents, Claude Code `Agent`), pass each worker the output of `wgo review prompt <stage> --run <RUN>` plus the specific slice paths. If running sequentially or without subagents, execute each stage in turn and write the same JSON artifacts into `<RUN>/cards/` and `<RUN>/lenses/`.

1. **Map (`slice-analyst`) + `gap-hunter`:**
   - Launch slice-analyst workers for every uncached slice batch (and `gap-hunter`, which does not need cards).
   - Each worker writes `<RUN>/cards/<slice-id>.json` and replies briefly.
2. **Lenses (`impact-lens`, `collaboration-lens`):**
   - Once all cards exist, launch the applicable lenses.
   - Each lens writes `<RUN>/lenses/<name>.json`.
3. **Read only summaries into orchestrator context:**
   - From `<RUN>/cards/*.json`: read only `theme_candidates`, `story`, and `notable` (via `jq`). Never dump full cards into context.
   - Read `<RUN>/lenses/*.json`.

## 4b. Focus path

```bash
wgo review slice <RUN> --focus "<term>, <synonym>, <TICKET-1>, <repo>"
```

- Matching is by case-insensitive substring (all words of a comma-separated term must match). Expand the user's focus into 3–6 terms (including matching epic keys or repos from `index.json`).
- If fewer than 3 items match, show the closest slice IDs and ask the user to rephrase.
- Otherwise run `deep-dive` (`wgo review prompt deep-dive --run <RUN>`) with the focus file path; it writes `<RUN>/deep-dives/<slug>.md`.
- In a focus-only run, audit `<RUN>/deep-dives/<slug>.md` (§6) and stop.

## 5. Reduce themes and draft the report

1. **Merge themes:** Combine card `theme_candidates` into **4–8 themes plus KTLO / Support** per the rubric. Two candidates naming the same *why* are one theme.
2. **Draft `<RUN>/draft.md`** using clickable Markdown links `[title](url)` for every cited item:

```markdown
# <Period> in review — <github login>

## Headline
<3–5 bullets from stats.json: PRs merged, work items shipped by band (`shipped_by_complexity`), Jira resolved/SP, reviews given, collaborators, repos/orgs>

## Themes
### <Theme> — <one-line why>
<story, 3–6 sentences, merged from slice stories>
- **Effectiveness:** <outcomes for this theme's items; notable rework>
- **Complexity:** <band mix; hardest item and its drivers>
- **Collaborators:** <names/teams from cards and collaboration lens>
- Key items: <3–6 links with a one-line what/why>

## Tiers
### Headline wins  ### Solid delivery  ### KTLO & support  ### Stalled / learning
(one line per entry with links, per rubric tier rules)

## Complexity × effectiveness
<impact lens matrix as a table, with example links per cell>

## Collaboration
<ratings with facts, top partners by team, reach, mentoring signals, notable reviews>

## Effectiveness ratings
<delivery / quality / leverage with facts>

## Brag doc
<8–12 "did X → enabled Y → evidence Z" bullets from card notables and impact top 10>

## Growth & gaps
<stalled themes, reciprocity notes, rework lessons, and questions from gap-hunter>

## Data caveats
<source errors, truncation, unenriched PRs, failed months, unlinked PRs, quiet months, approximate comment counts, Confluence pages found>
```

## 6. Audit, then finalize

1. Run `evidence-auditor` (`wgo review prompt evidence-auditor --run <RUN>`) on `<RUN>/draft.md`.
2. Apply every `cut` and `rewrite` from `<RUN>/lenses/audit.json` verbatim, and apply `understated` upgrades where evidence holds.
3. Write the final report to the user's requested path, or `~/.wgo/reviews/<LABEL>.md` by default.
4. Optionally generate the interactive HTML graph with `wgo review graph <LABEL> --format html` (writes `~/.wgo/reviews/<LABEL>.graph.html`).
5. Reply to the user with:
   - report path (and graph path if generated)
   - headline bullets
   - top 5 brag bullets
   - gap-hunter's questions for the user
   - offer of `focus:<theme>` deep dives for the top 2 themes

## Guardrails

- **Read-only everywhere** except `~/.wgo/cache/review`, `~/.wgo/reviews`, and user-requested output paths. Never comment on, transition, push, or edit PRs or tickets.
- **Cite item-level claims** with ledger URLs (except Confluence pages from `lenses/gaps.json` under Data caveats). Verify aggregate claims against run data such as `stats.json`. The auditor checks both.
- **Keep orchestrator context small.** Never read `ledger.jsonl` or whole slice files in full; use `jq` for targeted fields.
- **Graceful degradation.** If Jira or Confluence is unavailable, continue with remaining sources and note it in Data caveats.
- **People neutrality.** Focus on the reviewed developer's work; mention collaborators only where interactions appear in the data, and never rate other people.
