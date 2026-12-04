# Harness-Agnostic `wgo review` Integration

`wgo review` is self-contained inside the `wgo` binary:

```bash
wgo review collect --period 2026-H1       # collect GitHub, Jira, teams, releases, local context
wgo review slice                          # group into work items, slices, review digests, stats
wgo review runs                           # list collected runs
wgo review prompt --list                  # list embedded analysis stage prompts & rubric
wgo review graph --open                   # build & open the offline HTML influence graph
```

No Python environment, repo checkout, or Claude Code-specific `.claude/` directory is needed.

## Using with any AI coding harness

### Zero-install (any harness, now or future)
Ask your agent:
> Run `wgo review prompt` and follow the workflow for `2026-H1`.

Because `wgo review prompt [stage] --run <label>` emits the canonical workflow, rubric, and stage prompts directly from the binary, any harness with shell + file tools can execute the entire pipeline — either fanning out parallel subagents or running stages sequentially.

### OpenCode
`wgo setup opencode` automatically installs the `/wgo-review` slash command (`contrib/opencode/commands/wgo-review.md`).

Or install the open Agent Skill:
```bash
mkdir -p ~/.config/opencode/skills/wgo-review
cp contrib/review/SKILL.md ~/.config/opencode/skills/wgo-review/SKILL.md
```

### Antigravity
Install `contrib/review/SKILL.md` into Antigravity's skills directory (global or per-project):
```bash
mkdir -p ~/.gemini/antigravity/skills/wgo-review
cp contrib/review/SKILL.md ~/.gemini/antigravity/skills/wgo-review/SKILL.md
# or per-project:
mkdir -p .agents/skills/wgo-review
cp contrib/review/SKILL.md .agents/skills/wgo-review/SKILL.md
```

### Claude Code / Codex / other Agent Skills harnesses
Copy `contrib/review/SKILL.md` into your harness's skills directory (for example `~/.claude/skills/wgo-review/SKILL.md` or `~/.agents/skills/wgo-review/SKILL.md`).

## Configuration (`~/.wgo/config.toml`)

Customize org-specific bot accounts and Jira project keys without modifying code:

```toml
[review]
# Append org-specific service accounts to the built-in bot regex defaults:
extra_bot_logins = ['^myorg-internal$', '^myorg-pr-bot$']

# Or replace the built-in default bot list completely:
# bot_logins = ['\[bot\]$', '-bot$', '-automation$', '^github-actions']

# Extra Jira project keys to recognize in PR titles, branches, bodies, and commits:
jira_projects = ["PLAT", "SEC"]
```

Jira Story Points and Sprint custom fields inherit from `[jira.fields]` (or auto-discover via `twg`), and can be overridden per run with `--sp-field` and `--sprint-field`.
