---
description: Run wgo doctor and check for stranded work on main clones, missing specs, bookmark conflicts, or drifted rigs
---

`wgo doctor` output:

!`wgo doctor 2>&1`

`jj status` in current directory:

!`jj status 2>&1 || true`

Summarize any findings clearly and list exact non-destructive commands to resolve them (such as `wgo park --dry-run <repo>`, `jj bookmark set`, `wgo spec`, or `wgo rig sync`). Do not run mutating fixes unless asked.

$ARGUMENTS
