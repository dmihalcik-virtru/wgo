---
description: Create or switch to a wgo/jj workspace for a ticket, PR URL, or branch and move this OpenCode session into it
---

Target requested: `$ARGUMENTS`

1. Determine the right `wgo` workspace command for `$ARGUMENTS`:
   - If it's a GitHub PR/issue/branch URL or existing branch/PR reference, run `wgo to $ARGUMENTS` to create/locate the `jj` workspace.
   - If it's a new Jira ticket key (e.g. `DSPX-123`, `WGO-140`) or new branch name, run `wgo add $ARGUMENTS` (from the target repo's main clone) to create the `jj` workspace.
   - If `$ARGUMENTS` is empty, run `wgo ls` and ask which workspace to jump to using the `question` tool.
2. Once you have the workspace directory path, move the current OpenCode session to that directory via `execute` (`await tools.opencode.session.move({ directory })`).
3. On the next step (or after reporting the move), check `wgo .` and read any matching `spec/<TICKET>.md` file before making code edits.
