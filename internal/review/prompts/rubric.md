# Contribution Review Rubric

Every review analysis stage scores against this rubric so slices analyzed at different times land on the same scale. `wgo review collect` and `wgo review slice` compute the **mechanical** baseline (bands, outcomes, counts). Analysts only apply the **judgement** adjustments below and must record every change with evidence.

## Evidence rules (apply to everything)

1. Item-level claims cite at least one URL taken from the ledger, slice, card, or digest (a PR, ticket, review, or cross-reference). Aggregate claims must be traceable to run data such as `stats.json`.
2. Numbers are copied from the data, never estimated. If a number isn't in the data, leave it out.
3. If there is no evidence either way, write **"no signal"**. Don't infer impact from size, title, or seniority.
4. Separate *what happened* (merged, resolved, referenced) from *what it means* (enabled, unblocked). Meaning needs its own evidence: a downstream PR, a dependent ticket, or a reviewer's comment.
5. Bots (configured via `[review] bot_logins` / `extra_bot_logins` in `~/.wgo/config.toml`, defaulting to `*[bot]`, `*-bot`, `*-automation`, copilot, coderabbit, github-actions, dependabot, renovate, gemini-code-assist, github-advanced-security) are never collaborators and never count as downstream impact. `wgo review` already filters them out.
6. Comments on other people's PRs and issues (`pr_commented`, `issue_commented`) are matched on the item's last-updated date, not the comment date, so treat those counts as approximate. Reviews (`pr_reviewed`) are dated by your own review submissions and are exact.

## Outcome (per work item)

| Outcome | Meaning |
|---|---|
| `shipped` | A PR merged, or a ticket you resolved or moved was resolved Done, with no follow-up fix of yours pointing back at it after the merge |
| `shipped-with-rework` | Shipped, but a later *merged* fix of yours referenced one of its PRs, or one of its PRs was reverted |
| `reverted` | A merged `Revert …` PR references it, and nothing else in the item shipped |
| `in-flight` | A PR open less than 30 days at the end of the period, or a ticket you're working on that is still open (whatever its age) |
| `stalled` | A PR open 30 days or more at the end of the period |
| `abandoned` | Closed without merging, or resolved by you as Won't Do / Duplicate |
| `filed` | Only Jira tickets you reported and didn't resolve or move yourself, whoever later resolved them: triage, planning, or backlog-shaping |
| `n/a` | Direct commits or GitHub issues you filed, with no PR or ticket to judge them by. Read them as KTLO or context |
| `review` | Only reviews or comments on other people's work. Never sliced; the collaboration lens reads these from `reviews/<org>.json` |

**Analysts may change an outcome only with evidence:**
- A `stalled` PR superseded by a merged PR in the same item becomes `shipped`. Cite the superseding PR.
- An `abandoned` spike whose findings went into a spec or ticket becomes `shipped (exploratory)`. Cite where the findings went.

Text fields ending in `…[truncated]` were trimmed. If the missing part matters to a judgement, inspect the full source with read-only commands (`gh pr view --json ...`, `twg jira workitem get ...`).

## Complexity

The mechanical score per PR sums these points:

| Driver | Points |
|---|---|
| Lines changed ≥50 / ≥250 / ≥1000 | +1 / +2 / +3 |
| Files ≥5 / ≥15 / ≥40 | +1 / +2 / +3 |
| Human review threads + 2×changes-requested, ≥3 / ≥10 | +1 / +2 |
| More than 10 commits | +1 |
| Based on a branch other than `main`, `master`, `develop`, or `trunk` (a stack or `release/*` branch) | +1 |
| Dependency bump | capped at 2 |

A PR whose details couldn't be fetched has `complexity: null` and driver `not enriched`. It does not set its item's band, and the item records `"N PRs not enriched"` among its drivers.

Bands: **L** = 0–2 points, **M** = 3–4, **H** = 5–6, **XL** = 7+.

An item takes the highest band among its enriched PRs (no PRs starts at L). It moves up one band with 4+ PRs or 2+ repos, and is raised to at least H when its tickets carry 8+ story points. Story points count only at the item level.

**Judgement adjustments (at most one band, with written rationale):**
- **Down:** mostly generated/vendored/lockfile/fixture/mechanical-rename churn; large copy-paste; bulk docs-only edit.
- **Up:** small diff in a hard domain (crypto, protocol/wire formats, concurrency, security boundaries, data migrations, public API/ABI contracts); cross-team/org coordination; novel design backed by a spec/ADR; tricky production incident.
- **Never adjust** based on repo or ticket prestige.

## Ratings (1–10), used by lens stages

Anchor points: **2** = little or no signal, **5** = solid and typical for a senior engineer, **8** = clearly exceptional with evidence, **10** = exceptional and corroborated by multiple independent signals. Always cite 2–4 concrete facts.

| Rating | Measures | Main evidence |
|---|---|---|
| **Delivery** | how much planned work landed | share of work items shipped vs in-flight/stalled/abandoned, cycle times, Jira resolved Done and story points |
| **Quality** | whether it stayed landed | reverts, follow-up fixes, changes-requested rounds relative to size |
| **Leverage** | whether others built on it | `downstream_others`, others' PRs/tickets referencing yours, reusable tooling, docs, specs |
| **Breadth** | range of collaboration | distinct human collaborators, teams outside your own, orgs, repos |
| **Depth** | substance of collaboration | review comments per review, heaviest reviews, repeat partnerships |
| **Reciprocity** | balance of reviewing | reviews given vs received (~1:1 or better is healthy; a large deficit is a growth note, not a failing) |

## Themes

- A theme is a **why**, not a repo. Good: `"Large-file encryption & streaming format"`, `"Post-quantum KEM migration"`. Bad: `"org/platform work"`, `"misc fixes"`.
- Name themes in 3–7 words. Final report has **4–8 themes plus KTLO / Support** (dependency bumps, CI fixes, reviews-only work, triage).
- Each item belongs to only one theme — place it where it had the greatest effect.

## Tiers (in the final report)

| Tier | Contents |
|---|---|
| **Headline wins** | H/XL items that shipped, plus any item with leverage evidence |
| **Solid delivery** | M items that shipped, and groups of L items that together close out an epic |
| **KTLO & support** | reviews, bumps, CI, triage (`filed`) |
| **Stalled / learning** | stalled, abandoned, and reverted work, each with what was learned or why it stopped (only if evidenced) |
