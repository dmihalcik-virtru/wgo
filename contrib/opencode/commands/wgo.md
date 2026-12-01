---
description: Show current wgo/jj workspace snapshot, PRs, Jira ticket, spec, tasks, and active agents
---

Current workspace snapshot (`wgo-brief` & `wgo agent status`):

!`if [ -f ~/.agents/skills/wgo-brief/scripts/brief.py ]; then python3 ~/.agents/skills/wgo-brief/scripts/brief.py 2>&1 || wgo . 2>&1; else wgo . 2>&1; fi`

Active agent sessions across workspaces:

!`wgo agent status 2>&1`

Present this context concisely with clickable Markdown links. If instructions follow below, act on them using this workspace context:

$ARGUMENTS
