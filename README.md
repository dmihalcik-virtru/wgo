# <abbr title="what's going on">wgo</abbr>

Track local development context across Jujutsu (`jj`) workspaces, GitHub PRs, issue trackers, and AI coding agent sessions.

`wgo` keeps you oriented when juggling multiple branches, workspaces, repositories, and parallel agent sessions:

- **Jump to any GitHub URL:** `wto https://github.com/owner/repo/pull/42` clones if needed, creates an isolated `jj` workspace, and `cd`s into it.
- **See everything at a glance:** `wgo .`, `wgo status`, `wgo statusline`, and the loopback web dashboard (`wgo dash`) surface dirty state, PR/CI status, reviews, tickets, and active AI agents.
- **Keep a human-editable `~/.plan`:** Annotate branches, track tasks, and group multi-repo bookmarks into named efforts without losing manual edits.
- **Align stacked PRs from `jj`:** `wgo sync` derives stack topology directly from the `jj` DAG and updates GitHub PR bases and stack summary blocks.
- **Collect evidence-backed reviews & debug shipped binaries:** `wgo review` builds contribution graphs from GitHub/Jira/local history; the optional `wgo-rig` plugin reconstructs exact shipped Go dependency trees.

---

## Installation

### Prerequisites

- **Go 1.26+** (to install or build from source)
- **[`jj`](https://jj-vcs.github.io/jj/latest/install-and-setup/) (Jujutsu) 0.42+** — required at runtime (`wgo` performs all VCS operations via `jj`, never the `git` CLI)
- **GitHub credentials** — `GITHUB_TOKEN`, or [GitHub CLI](https://cli.github.com/) (`gh`) installed so `wgo` can resolve credentials via `gh auth token` (API calls go directly to `api.github.com`)
- ***(Optional, for Jira integration)*** **[`twg`](https://teamworkgraph.com/)** — Atlassian's Teamwork Graph CLI. All Jira features (`wgo dash` ticket/sprint views, `wgo add` Jira enrichment, and Jira collection in `wgo review`) degrade gracefully when `twg` is absent.

### Install with `go install`

```bash
# Install the wgo CLI
go install github.com/dmihalcik-virtru/wgo/cmd/wgo@latest

# Optional: install the wgo-rig plugin (enables `wgo rig ...`)
go install github.com/dmihalcik-virtru/wgo/rig/cmd/wgo-rig@latest
```

### Build from Source

```bash
git clone https://github.com/dmihalcik-virtru/wgo.git
cd wgo

go install ./cmd/wgo
go install ./rig/cmd/wgo-rig   # optional wgo-rig plugin
```

The root `go.work` wires both modules together locally so `./rig` builds against your checkout.

### Shell Alias & Tab Completion

Add a `wto` helper to `~/.zshrc` or `~/.bashrc` to jump straight into any GitHub PR, branch, or issue:

```zsh
wto() {
  local dir
  dir=$(wgo to "$@") && cd "$dir"
}
```

Enable tab completion for your shell:

```bash
# Zsh (~/.zshrc)
eval "$(wgo completion zsh)"

# Bash (~/.bashrc)
eval "$(wgo completion bash)"

# Fish
wgo completion fish > ~/.config/fish/completions/wgo.fish
```

---

## Core Workflows

### Jump to Any GitHub URL (`wgo to`)

`wgo to` resolves a GitHub PR, branch, issue, or repository URL to a local `jj` workspace and prints only its path on stdout (progress goes to stderr, so `cd $(wgo to ...)` and `wto ...` compose cleanly):

```bash
wto https://github.com/acme/platform/pull/123       # PR checkout in worktrees_dir
wto https://github.com/acme/platform/tree/feat/auth # branch workspace
wto https://github.com/acme/platform/issues/42      # new branch + workspace for issue
wto https://github.com/acme/platform                # trunk clone in mains_dir
```

`wgo` enforces a predictable directory layout:

| Path | Holds |
|------|-------|
| `<mains_dir>/<owner>/<repo>` | Colocated main clone kept clean on trunk |
| `<worktrees_dir>/<slug>/<repo>` | Secondary `jj` workspace per branch, ticket, or issue |
| `<worktrees_dir>/pr-<N>-<slug>/<owner>/<repo>` | Secondary `jj` workspace per PR |
| `<rig.dir>/<name>/src/<checkout>` | Pinned checkouts managed by `wgo rig` |

> **Note on `jj` colocation:** Main clones under `mains_dir` are Git-colocated (`jj git clone --colocate`), so Git-aware editors and tools work there. Secondary workspaces added via `jj workspace add` are plain `jj` workspaces without a `.git/` directory (a `jj` constraint).

### At-a-Glance Context & Prompt (`wgo .`, `wgo status`, `wgo statusline`)

```bash
wgo .                             # current repo, bookmark, commit, PR/CI, spec, tasks
wgo ls                            # all discovered repositories and annotations
wgo status                        # activity across all discovered repos
wgo status --watch                # live-updating terminal view
wgo status --filter dirty         # only workspaces with uncommitted changes
wgo status --sort activity        # sort by most recent commit
wgo -C /path/to/repo .            # target another directory without cd
```

`wgo statusline` renders a fast, colored, OSC8-clickable single line for shell or AI-harness prompts. It reads PR and Jira state strictly from `~/.wgo/cache/` (zero blocking network calls on the hot path; exits cleanly outside a `jj` workspace):

```bash
wgo statusline
# wgo feat/plan-parser* [TEAM-131] ↑2 #42 open
```

Useful flags: `--json`, `--format '<go-template>'`, `--no-color`, `--siblings`, and `--refresh` (for background cache warming). See [`contrib/statusline.sh`](contrib/statusline.sh) for zsh, fish, and Claude Code status-line integration.

### Plan, Tasks & Multi-Repo Efforts (`wgo plan`, `wgo add`, `wgo join`)

`wgo` maintains a human-editable Markdown plan at `~/.wgo/plan.md` (symlinked to `~/.plan`). Manual edits, custom sections, prose, and code fences are preserved verbatim — `wgo` only rewrites the specific lines it was asked to change.

```bash
wgo plan                                            # display ~/.plan
wgo plan edit                                       # open ~/.plan in $EDITOR
wgo plan add "Fix token refresh on retry"           # annotate current branch

wgo add "reproduce token refresh race"              # add a task to ~/.plan
wgo add '#42'                                       # workspace + spec from a GitHub issue
wgo add --github "fix token refresh" --github-labels bug
wgo add TEAM-2674 "rotate keys" -r acme/api -r acme/web
wgo join acme/cli                                   # add another repo to the current workspace
```

Group related bookmarks across repositories into named **efforts**:

```bash
wgo plan effort add "Rotate signing keys" -d "Migrate API and SDK to v2 keys"
wgo plan effort link "Rotate signing keys" acme/api:rotate-keys
wgo plan effort unlink "Rotate signing keys" acme/api:rotate-keys
wgo plan effort remove "Rotate signing keys"
```

### AI Agent Sessions (`wgo agent`, `wgo setup`)

Track which AI coding agents are active in which workspaces so parallel sessions don't collide on the same bookmark:

```bash
wgo agent status                  # list active agent sessions and conflicts
wgo setup opencode                # install the OpenCode plugin and slash commands
```

Integration guides for hooks and skills live in `contrib/`:

- [wto skill](contrib/wto/SKILL.md): prepare GitHub workspaces across projects, check provenance, and choose isolation for unfamiliar forks.
- [Claude Code](contrib/claude-code-hooks.md)
- [OpenCode](contrib/opencode/README.md)
- [Codex](contrib/codex-hooks.md)
- [Antigravity](contrib/antigravity-hooks.md)

### Workspace Hygiene (`wgo doctor`, `wgo park`, `wgo clean`)

```bash
wgo doctor                        # report stranded main-clone work, stale workspaces, drift
wgo park --dry-run                # preview moving stranded work off a main clone
cd $(wgo park)                    # relocate stranded work into its own workspace and return main to trunk

wgo clean --dry-run               # preview merged/closed worktrees, branches, and forks to remove
wgo clean --worktrees             # remove merged/closed PR workspaces and forget missing jj workspaces
wgo clean --branches              # remove local merged bookmarks
wgo clean --repos                 # remove unused fork checkouts
wgo clean --remote                # close draft/stale PRs on GitHub (interactive)
```

`wgo doctor` is read-only. `wgo park` is opt-in, preflight-checks everything before mutating, and rolls back on failure.

---

## Stacked Pull Requests

When a change is too big for one PR, split it into a stack of small, dependent bookmarked commits in `jj` and let `wgo sync` keep GitHub aligned. Each PR targets the nearest ancestor bookmark with an open PR as its base instead of `main`.

`jj`'s commit DAG is the single source of truth — when you edit a lower commit, `jj` automatically rebases every descendant. `wgo sync` only updates GitHub state (PR bases, fenced `<!-- wgo-stack -->` summary blocks, and optional native GitHub Stacks via `gh stack link`):

```bash
# 1. Build a chain of bookmarked commits in jj
wgo to https://github.com/acme/api/pull/42 --on feat/01-refactor
jj new feat/01-refactor -m "feat: add plumbing"
jj bookmark create feat/02-plumbing -r @
jj git push --bookmark feat/01-refactor --bookmark feat/02-plumbing

# 2. Preview PR creation, base retargeting, and stack marker updates
wgo sync --create-prs --bookmark feat/01-refactor --bookmark feat/02-plumbing --dry-run

# 3. Open draft PRs and align bases/markers
wgo sync --create-prs --bookmark feat/01-refactor --bookmark feat/02-plumbing

# 4. After a parent PR merges or commits move, re-align PR bases
wgo sync                  # all discovered jj repos
wgo sync --repo .         # single repository
```

> **Tip:** `--create-prs` considers every bookmark in the DAG (except `wgo`'s `pr-<N>-` pins). Scope it with `--bookmark` and preview with `--dry-run` first.

---

## Live Dashboard & PR Triage (`wgo dash`, `wgo pr triage`)

`wgo dash` serves a local web dashboard on `127.0.0.1:8766` combining efforts, `jj` workspaces, open/recent PRs, CI checks, review wait times, Jira tickets/sprints, and active AI agents — with change tracking ("since last look") and a unified query language shared across the UI and CLI.

```bash
wgo dash                                           # open http://127.0.0.1:8766
wgo dash --no-open --port 8800                     # serve without launching a browser
wgo dash --json                                    # snapshot from local caches as JSON
wgo dash --json --refresh                          # fetch stale remote data first
wgo dash --md --query 'kind:pr;prstate:open'       # Markdown extract of matching rows
wgo dash --md --preset shipped --layout table      # saved filter rendered as a table
wgo dash --md --view sprint                        # active sprint summary & Jira mismatches
```

### Views & Queries

The dashboard includes **Overview & Linked Filters**, **Table**, **Scatter** (waiting time vs. size), **CI Grid** (distinguishing PR-specific failures from repo-wide systemic failures), **Timeline** (draft/waiting/changes-requested stretches per PR), **Sprint** (Jira progress vs. code), and **Planning** views.

Queries join `[!]field:value` clauses with `;` (`prstate:open,draft`, `repo:*`, `activity:-7d..`, `updated_ago:>=90`), supporting `@me` and `@people`. Built-in presets (configurable under `[dash.filters]`):

| Preset | Query | Answers |
|--------|-------|---------|
| `my-move` | `move_people:@me` | Your PRs needing action and reviews requested of you |
| `waiting-reviewers` | `kind:pr;move:reviewer` | PRs waiting on reviewers |
| `push-reviewers` | `kind:pr;move:reviewer,nobody;ci:green,systemic_only` | Ready PRs worth nudging where CI is green |
| `nobody` | `kind:pr;move:nobody` | Ready PRs with no reviewer and no approval |
| `review-inbox` | `kind:pr;requested_from:@me` | Reviews explicitly requested of you |
| `shipped` | `kind:pr;prstate:merged;merged:-7d..` | PRs merged in the last week |
| `close-candidates` | `kind:pr;prstate:open,draft;updated_ago:>=90` | Open PRs untouched for 90+ days |
| `jira-out-of-sync` | `kind:ticket;mismatch:*` | Tickets whose Jira status disagrees with linked PRs |
| `sprint` | `kind:ticket;sprint_state:active` | Active sprint tickets |

### Workspace Actions & Security Model

Selecting a workspace in `wgo dash` offers **Open tab**, **Resume** (for `claude`, `codex`, or `opencode`), **Editor**, **Plan**, and **Spec** buttons. Action endpoints only accept requests from the page served by the current `wgo dash` process:

- Bound to loopback (`127.0.0.1`) only, with strict `Origin` and `Host` validation and no CORS headers.
- Authenticated by a per-run 256-bit `X-Wgo-Token` header verified in constant time.
- Requests pass only workspace IDs (never filesystem paths or shell commands); the server re-resolves each workspace inside `[discovery] base_dirs` after symlink checks and executes allowlisted argv commands without a shell.

### PR Triage

Sort your open PRs into actionable buckets and maintain a dated Markdown worklist:

```bash
wgo pr triage             # write a dated triage worklist
wgo pr triage --resync    # tick off merged/closed PRs and append newly opened ones
```

---

## Contribution Reviews (`wgo review`)

`wgo review` collects, slices, and visualizes contribution evidence across GitHub, Jira (via `twg`), and local `jj` workspaces, and embeds harness-agnostic analysis prompts usable from any terminal or AI coding agent:

```bash
wgo review collect --period 2026-H1       # collect GitHub, Jira, releases, and local history
wgo review slice                          # group into work items, digests, and stats
wgo review slice --focus "zip64, auth"    # build a focused deep-dive slice
wgo review graph --open                   # open a self-contained offline HTML influence graph
wgo review prompt                         # print the workflow prompt (or --list for stages)
wgo review runs                           # list collected runs
```

See [`contrib/review/README.md`](contrib/review/README.md) for agent harness setup (OpenCode, Claude Code, Codex, Antigravity).

---

## Debugging Shipped Artifacts (`wgo rig`)

> **Optional plugin:** `wgo rig` lives in the `rig/` Go submodule (`github.com/dmihalcik-virtru/wgo/rig`) and is discovered on `PATH` as `wgo-rig`. Install it with `go install github.com/dmihalcik-virtru/wgo/rig/cmd/wgo-rig@latest`.

A **rig** is a disposable directory of sparse, tag-pinned `jj` workspaces wired together by a generated `go.work`, matching the exact module commits that shipped in a released Go binary or tag:

```bash
# Build a rig from a shipped Go binary's embedded build info (or from a repo@tag)
cd $(wgo rig new server-2.7.1 --from-binary ./server)
cd $(wgo rig new server-2.7.1 --from acme/server@v2.7.1)

# Point Go tooling at the rig's go.work
source env.sh                               # or: eval "$(wgo rig show server-2.7.1 --env)"

# Verify dependencies haven't drifted from what shipped
wgo rig verify server-2.7.1                 # check MVS resolution (--freeze to pin drifted deps)
wgo rig doctor                              # detect checkouts moved off their pin
wgo rig sync server-2.7.1 --prune           # bring checkouts back in line
wgo rig ls                                  # list rigs
wgo rig rm server-2.7.1                     # forget jj workspaces and delete the rig directory
```

Rigs live under `[rig] dir`, separate from `worktrees_dir`, and are skipped by `wgo ls`, `wgo status`, and `wgo clean`.

---

## Configuration

`wgo` creates `~/.wgo/config.toml` on first run. All sections have sensible defaults:

```toml
[discovery]
base_dirs = ["/Users/you/Documents/GitHub"]
scan_depth = 4
exclude_patterns = ["node_modules", ".cache", "vendor", "dist"]

[worktree]
mains_dir = "/Users/you/Documents/GitHub/mains"
worktrees_dir = "/Users/you/Documents/GitHub/worktrees"

[rig]
dir = "/Users/you/Documents/GitHub/rigs"
org_prefixes = ["github.com/acme"]   # required for `wgo rig new` (or pass --org)
sparse = true
verify_on_new = true
freeze = false

[sync]
create_prs = false
gh_stack = "auto"                    # "auto" | "on" | "off"

[dash]
port = 8766
days = 14
refresh_seconds = 30
# terminal = "command"
# terminal_command = ["wezterm", "start", "--cwd", "{workspace}"]
# resume = "claude"                  # "claude" | "codex" | "opencode"
# editor = "zed"

# [[dash.people]]
# github = "alice"
# jira = "alice@example.com"
# name = "Alice"

# [dash.filters]
# api-prs = "kind:pr;repo:acme/api;!prstate:merged,closed"

# [jira]                             # optional; uses twg when installed
# board = 42
# default_project = "TEAM"
# [jira.fields]
# story_points = "customfield_10016"
# sprint       = "customfield_10020"
# team         = "customfield_10001"

# [review]
# extra_bot_logins = ['^myorg-automation$']
# jira_projects = ["TEAM"]

[ui]
icons = false
tilde_home = true
```

### Files Maintained by `wgo`

- `~/.plan` — symlink to `~/.wgo/plan.md`
- `~/.wgo/plan.md` — human-editable Markdown plan
- `~/.wgo/config.toml` — configuration
- `~/.wgo/state.json` — discovered repositories, annotations, efforts, and agent sessions
- `~/.wgo/cache/` — TTL caches for GitHub PRs/issues, Jira tickets/sprints, dashboard snapshots, and review runs

---

## Commands Reference

| Command | Description |
|---------|-------------|
| `wgo .` | Show current repository/workspace context |
| `wgo statusline` | Fast, local-only single-line context for shell and agent prompts |
| `wgo -C <dir> <cmd>` | Run any command as if started in `<dir>` |
| `wgo to <url> [--on <branch>]` | Resolve a GitHub PR, branch, issue, or repo URL to a local workspace |
| `wgo add <task\|#issue\|TICKET>` | Add a task to `~/.plan` or create workspace(s) and spec |
| `wgo join <repo>` | Add a repo to the current multi-repo workspace on the same branch |
| `wgo plan [add\|edit\|effort]` | View/edit `~/.plan`, annotate branches, and manage multi-repo efforts |
| `wgo ls` | List all discovered repositories |
| `wgo status [--watch] [--filter ...] [--sort ...]` | Status overview across all discovered repos |
| `wgo dash [--json\|--md] [--query ...] [--preset ...]` | Live local web dashboard and Markdown/JSON extracts |
| `wgo pr triage [--resync]` | Bucket open PRs into a dated Markdown worklist |
| `wgo sync [--dry-run] [--create-prs] [--bookmark ...]` | Align GitHub PR bases and stack markers from the `jj` DAG |
| `wgo spec [new\|ls\|check]` | Create, list, or validate ticket spec files |
| `wgo agent [status\|start\|heartbeat\|stop\|hook]` | Track AI coding agent sessions across workspaces |
| `wgo review [collect\|slice\|graph\|prompt\|runs]` | Collect, slice, explore, and prompt contribution reviews |
| `wgo doctor` | Report stranded main-clone work, stale workspaces, and drift |
| `wgo park [--dry-run] [--name <slug>]` | Relocate stranded work from a main clone into its own workspace |
| `wgo clean [--dry-run] [--worktrees\|--branches\|--repos\|--remote]` | Prune merged/closed workspaces, branches, forks, and stale PRs |
| `wgo rig [new\|ls\|show\|verify\|doctor\|sync\|add\|rm]` | Debug shipped Go artifacts with pinned workspaces (via `wgo-rig`) |
| `wgo setup opencode` | Install the optional OpenCode plugin and slash commands |
| `wgo completion [zsh\|bash\|fish\|powershell]` | Generate shell completions |

Run `wgo <command> --help` for full flag and configuration details.

---

## Development

```bash
go build ./cmd/wgo ./rig/cmd/wgo-rig     # build both binaries via go.work
go vet ./... ./rig/...                   # static analysis
go test ./... ./rig/...                  # run all tests (requires jj >= 0.42)
GOWORK=off go mod tidy                   # tidy root module
GOWORK=off go -C rig mod tidy            # tidy rig submodule
```

See [CONTRIBUTING.md](CONTRIBUTING.md) and [AGENTS.md](AGENTS.md) for architecture notes, commit conventions, and testing guidelines.

## Security & License

- **Security:** See [SECURITY.md](SECURITY.md) for vulnerability reporting and security design notes.
- **License:** [MIT](LICENSE) — Copyright (c) 2026 Virtru Corporation.
- **Acknowledgments:** `wgo` draws architectural inspiration from [gwq](https://github.com/d-kuro/gwq) and [workset](https://github.com/strantalis/workset).
