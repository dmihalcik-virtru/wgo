---
description: Inspect the current jj change (@) and split mixed or oversized (>200 line) work into focused jj changes
---

Current `jj` working copy status and diff stat:

!`jj status && jj diff --stat -r @`

Recent `jj` stack history:

!`jj log -r 'trunk()..@ | @' -n 10`

Review the changes in `@` against our change discipline (~200 changed lines per change excluding lockfiles/generated code; separate refactors from behavior changes; one verified logical step per change):
1. If `@` is already small and cohesive, ensure it has a clear `jj describe -m "..."` (why, what changed, how verified) and report back in one short paragraph.
2. If `@` mixes concerns or exceeds ~200 lines of hand-written code, propose or execute non-interactive splits using `jj split -m "<description>" <explicit-paths...>` (never run bare interactive `jj split`), verifying tests on each resulting change.

$ARGUMENTS
