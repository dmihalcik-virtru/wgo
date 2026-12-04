---
description: Run an evidence-backed contribution review using wgo review (collect, slice, analyze, audit, report)
---

Run a contribution review using the self-contained `wgo review` CLI workflow.

Available review runs:

!`wgo review runs 2>&1`

Workflow instructions from `wgo review prompt workflow`:

!`wgo review prompt workflow 2>&1`

Follow the workflow above for the user's request below. When fanning out `slice-analyst`, `gap-hunter`, `collaboration-lens`, `impact-lens`, `deep-dive`, or `evidence-auditor`, spawn `general` subagents and pass each subagent the output of `wgo review prompt <stage> --run <RUN>` (plus any assigned slice file paths) so every stage uses the canonical prompts and rubric:

$ARGUMENTS
