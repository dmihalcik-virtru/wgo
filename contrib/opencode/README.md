# OpenCode V2 integration for `wgo` + `jj`

`contrib/opencode/` provides first-party [OpenCode V2](https://opencode.ai) (`>=2.4`) integration for `wgo` and Jujutsu (`jj`) across the OpenCode background server, terminal UI (TUI), and OpenCode Desktop app:

- **Agent session lifecycle (`wgo agent hook --tool opencode`)** — reports OpenCode sessions (`SessionStart`, `UserPromptSubmit`, `PostToolUse`, `Notification`, `Interrupt`, `Stop`, `SessionEnd`) so `wgo agent status`, `wgo statusline`, `wgo .`, and `wgo dash` show OpenCode sessions alongside Claude Code, Codex, and Antigravity. Native `edit`, `write`, `patch`, and `multiedit` events track `Focus` inside multi-repo workspace groups or `wgo rig` folders. Quiet conversations expire after an hour even if the background service remains open.
- **Dynamic session guardrails** — injects per-session instructions (`ctx.session.instructions.entry`) when `@` exceeds ~200 changed lines (`JJ_CHANGE_LINE_LIMIT`, excluding lockfiles/vendor/generated code) or when a main `jj` clone has work stranded off `trunk()`, and removes them automatically once resolved.
- **Jujutsu VCS provider (`id: "jj"`)** — registers `jj` as the default VCS provider in `jj` repositories (both colocated main clones and non-colocated secondary `jj` workspaces without `.git/`), implementing `info`, `base` (`trunk()`), `branches` (local bookmarks), `status` (`jj diff -r @`), and `diff` (`working`, `committed`, and branch modes). All reads pass `--ignore-working-copy`.
- **`wgo-jj` worktree strategy (`id: "wgo-jj"`)** — creates secondary `jj` workspaces at `<worktrees_dir>/<slug>/<repo>` (reading `worktrees_dir` from `~/.wgo/config.toml`), creates a matching bookmark when none is given, lists `jj` workspaces, and safely forgets/removes secondary workspaces while refusing to delete main clones or non-empty `@` changes without `force`.
- **TUI status badge & `/wgo-refresh` (`id: "wgo.tui"`)** — appends a live compact status badge to `home.footer.status` and `prompt.footer.status` (bookmark/change, ticket + Jira status, PR + CI state, `>200L` warning, `stranded@main`, and `⚠agent-conflict`) and adds `/wgo-refresh` (`Refresh wgo PR & Jira status`) to the command palette and slash menu.
- **OpenCode Desktop `ComposerPill` (`gui-experimental.cjs`)** — renders an interactive `wgo Workspace Context` pill above the Desktop composer with one-click rows for the GitHub branch, Jira/GitHub ticket, open PRs & failing CI checks, `spec/<ID>.md`, file manager reveal, and PR/Jira refresh.
- **Global slash commands** — `/wgo`, `/wgo-to`, `/jj-split`, `/wgo-doctor`, and `/wgo-review`.

## Directory layout

```text
contrib/opencode/
├── README.md                  # Setup guide, permissions, verification
├── AGENTS.md                  # Reference ~/.config/opencode/AGENTS.md
├── cli.json                   # Reference ~/.config/opencode/cli.json
├── commands/                  # Global slash commands -> ~/.config/opencode/commands/
│   ├── jj-split.md
│   ├── wgo-doctor.md
│   ├── wgo-review.md
│   ├── wgo-to.md
│   └── wgo.md
├── plugins/
│   └── wgo/                   # Runtime plugin directory (loaded directly by OpenCode)
│       ├── gui-experimental.cjs
│       ├── index.ts
│       ├── jj.ts
│       ├── rpc.ts
│       └── tui.tsx
└── plugin-src/                # Separated TypeScript + Vite build workspace
    ├── bun.lock
    ├── package.json
    ├── tsconfig.json
    ├── vite.config.ts
    ├── src/
    │   ├── gui.tsx
    │   ├── index.ts
    │   ├── jj.ts
    │   ├── rpc.ts
    │   └── tui.tsx
    └── test/
        └── jj.test.ts
```

### Why `plugins/wgo/` and `plugin-src/` are separated

OpenCode V2 loads local plugin directories in two ways:
1. If a directory has a `package.json` with `name` and `exports`, `Host.resolve` resolves entrypoints as a package (which can conflict with OpenCode's host `@opencode/plugin` instance if a local `node_modules/` tree is present).
2. Without a `package.json`, OpenCode resolves root filenames (`index.ts`, `tui.tsx`, `rpc.ts`, and `gui-experimental.cjs`) directly against its built-in runtime — requiring **neither Bun nor Vite at runtime**.

Keeping the TypeScript/Vite build workspace in sibling `plugin-src/` keeps `plugins/wgo/` (and its ancestor directories) free of `package.json` and `node_modules/`, so `plugins/wgo/` loads cleanly whether copied or symlinked.

## Prerequisites

Ensure `wgo` and `jj` (`>=0.42`) are installed. The plugin automatically prepends `~/.local/bin`, `~/go/bin`, `/opt/homebrew/bin`, and `/usr/local/bin` to subprocess `PATH` so OpenCode Desktop (when launched without a login shell) finds `wgo`, `jj`, and `twg`.

## Installation

Run `wgo setup opencode` to install the runtime plugin, slash commands, and
`./plugins/wgo` registration from the running `wgo` binary. The command keeps
existing JSONC comments, permissions, and unrelated plugins. Use
`wgo setup opencode --dry-run` to preview every change,
`wgo setup opencode --check` to diagnose missing tools or installed-file drift,
and `wgo setup opencode --uninstall` to remove files recorded in its manifest.
Pass `--commands=false` to skip installing slash commands. The config directory
comes from `OPENCODE_CONFIG_DIR`, then `XDG_CONFIG_HOME/opencode`, then
`~/.config/opencode`.

The command does not merge the example shell permissions, `cli.json`, or
`AGENTS.md` below; review and add those settings to suit your environment.
It refuses to replace an existing plugin directory or command file that it did
not install. If you previously copied or symlinked these files manually, move
them aside before using the command.

### Optional task context

To include local workspace, effort, plan, spec, and pending task context in
OpenCode's model requests, replace the `"./plugins/wgo"` entry in `plugins`
with this object in `opencode.jsonc`:

```json
{ "package": "./plugins/wgo", "options": { "taskContext": true } }
```

The plugin reads `wgo agent context` at the session's location before each
agent model request, including the first request after compaction. Context is
limited to 4 KiB and is added to the model request without altering chat
history or agent status. The command uses only local data. To turn it off,
remove `taskContext` or set it to `false`.

### Manual installation: runtime plugin and slash commands

From the root of your `wgo` checkout, symlink (recommended so updates track `wgo`) or copy `plugins/wgo` and `commands/*.md` into `~/.config/opencode/`:

```bash
mkdir -p ~/.config/opencode/plugins ~/.config/opencode/commands

# Symlink (stays up to date with your wgo checkout):
ln -sfn "$PWD/contrib/opencode/plugins/wgo" ~/.config/opencode/plugins/wgo
for cmd in "$PWD"/contrib/opencode/commands/*.md; do
  ln -sfn "$cmd" ~/.config/opencode/commands/"$(basename "$cmd")"
done
```

Or copy instead of symlinking:

```bash
mkdir -p ~/.config/opencode/plugins ~/.config/opencode/commands
cp -R contrib/opencode/plugins/wgo ~/.config/opencode/plugins/
cp contrib/opencode/commands/*.md ~/.config/opencode/commands/
```

### 2. Enable the plugin and `wgo`/`jj` permissions in `~/.config/opencode/opencode.jsonc`

Merge `"plugins": ["./plugins/wgo"]` and the `wgo`/`jj`/`git` shell permission rules below into `~/.config/opencode/opencode.jsonc` (preserving your existing `providers`, `mcp`, `model`, and other rules). OpenCode evaluates `permissions` in order where the **last matching rule wins**, so keep the mutating `ask`/`deny` guards after broader `allow` rules:

```jsonc
{
  "$schema": "https://opencode.ai/config.json",
  "plugins": [
    "./plugins/wgo"
  ],
  "permissions": [
    { "action": "shell", "resource": "*", "effect": "ask" },

    // Git read-only inspection (mutations ask below so agents use jj + wgo).
    { "action": "shell", "resource": "git status *", "effect": "allow" },
    { "action": "shell", "resource": "git diff *", "effect": "allow" },
    { "action": "shell", "resource": "git log *", "effect": "allow" },
    { "action": "shell", "resource": "git show *", "effect": "allow" },
    { "action": "shell", "resource": "git rev-parse *", "effect": "allow" },
    { "action": "shell", "resource": "git remote -v", "effect": "allow" },
    { "action": "shell", "resource": "git fetch *", "effect": "allow" },
    { "action": "shell", "resource": "git worktree *", "effect": "ask" },
    { "action": "shell", "resource": "git add *", "effect": "ask" },
    { "action": "shell", "resource": "git commit *", "effect": "ask" },

    // Jujutsu inspection and ordinary local history/bookmark editing.
    { "action": "shell", "resource": "jj --version", "effect": "allow" },
    { "action": "shell", "resource": "jj version", "effect": "allow" },
    { "action": "shell", "resource": "jj help", "effect": "allow" },
    { "action": "shell", "resource": "jj help *", "effect": "allow" },
    { "action": "shell", "resource": "jj root", "effect": "allow" },
    { "action": "shell", "resource": "jj status", "effect": "allow" },
    { "action": "shell", "resource": "jj status *", "effect": "allow" },
    { "action": "shell", "resource": "jj st", "effect": "allow" },
    { "action": "shell", "resource": "jj st *", "effect": "allow" },
    { "action": "shell", "resource": "jj diff", "effect": "allow" },
    { "action": "shell", "resource": "jj diff *", "effect": "allow" },
    { "action": "shell", "resource": "jj log", "effect": "allow" },
    { "action": "shell", "resource": "jj log *", "effect": "allow" },
    { "action": "shell", "resource": "jj show", "effect": "allow" },
    { "action": "shell", "resource": "jj show *", "effect": "allow" },
    { "action": "shell", "resource": "jj evolog", "effect": "allow" },
    { "action": "shell", "resource": "jj evolog *", "effect": "allow" },
    { "action": "shell", "resource": "jj interdiff *", "effect": "allow" },
    { "action": "shell", "resource": "jj file annotate *", "effect": "allow" },
    { "action": "shell", "resource": "jj file list", "effect": "allow" },
    { "action": "shell", "resource": "jj file list *", "effect": "allow" },
    { "action": "shell", "resource": "jj file search *", "effect": "allow" },
    { "action": "shell", "resource": "jj file show *", "effect": "allow" },
    { "action": "shell", "resource": "jj bookmark list", "effect": "allow" },
    { "action": "shell", "resource": "jj bookmark list *", "effect": "allow" },
    { "action": "shell", "resource": "jj b list", "effect": "allow" },
    { "action": "shell", "resource": "jj b list *", "effect": "allow" },
    { "action": "shell", "resource": "jj b l", "effect": "allow" },
    { "action": "shell", "resource": "jj b l *", "effect": "allow" },
    { "action": "shell", "resource": "jj tag list", "effect": "allow" },
    { "action": "shell", "resource": "jj tag list *", "effect": "allow" },
    { "action": "shell", "resource": "jj op log", "effect": "allow" },
    { "action": "shell", "resource": "jj op log *", "effect": "allow" },
    { "action": "shell", "resource": "jj op show", "effect": "allow" },
    { "action": "shell", "resource": "jj op show *", "effect": "allow" },
    { "action": "shell", "resource": "jj op diff", "effect": "allow" },
    { "action": "shell", "resource": "jj op diff *", "effect": "allow" },
    { "action": "shell", "resource": "jj git remote list", "effect": "allow" },
    { "action": "shell", "resource": "jj git remote list *", "effect": "allow" },
    { "action": "shell", "resource": "jj git root", "effect": "allow" },
    { "action": "shell", "resource": "jj workspace list", "effect": "allow" },
    { "action": "shell", "resource": "jj workspace list *", "effect": "allow" },
    { "action": "shell", "resource": "jj workspace root", "effect": "allow" },
    { "action": "shell", "resource": "jj workspace root *", "effect": "allow" },
    { "action": "shell", "resource": "jj config list", "effect": "allow" },
    { "action": "shell", "resource": "jj config list *", "effect": "allow" },
    { "action": "shell", "resource": "jj new", "effect": "allow" },
    { "action": "shell", "resource": "jj new *", "effect": "allow" },
    { "action": "shell", "resource": "jj describe", "effect": "allow" },
    { "action": "shell", "resource": "jj describe *", "effect": "allow" },
    { "action": "shell", "resource": "jj desc", "effect": "allow" },
    { "action": "shell", "resource": "jj desc *", "effect": "allow" },
    { "action": "shell", "resource": "jj commit", "effect": "allow" },
    { "action": "shell", "resource": "jj commit *", "effect": "allow" },
    { "action": "shell", "resource": "jj ci", "effect": "allow" },
    { "action": "shell", "resource": "jj ci *", "effect": "allow" },
    { "action": "shell", "resource": "jj edit *", "effect": "allow" },
    { "action": "shell", "resource": "jj next", "effect": "allow" },
    { "action": "shell", "resource": "jj next *", "effect": "allow" },
    { "action": "shell", "resource": "jj prev", "effect": "allow" },
    { "action": "shell", "resource": "jj prev *", "effect": "allow" },
    { "action": "shell", "resource": "jj squash", "effect": "allow" },
    { "action": "shell", "resource": "jj squash *", "effect": "allow" },
    { "action": "shell", "resource": "jj split", "effect": "allow" },
    { "action": "shell", "resource": "jj split *", "effect": "allow" },
    { "action": "shell", "resource": "jj rebase *", "effect": "allow" },
    { "action": "shell", "resource": "jj absorb", "effect": "allow" },
    { "action": "shell", "resource": "jj absorb *", "effect": "allow" },
    { "action": "shell", "resource": "jj bookmark create *", "effect": "allow" },
    { "action": "shell", "resource": "jj bookmark set *", "effect": "allow" },
    { "action": "shell", "resource": "jj bookmark move *", "effect": "allow" },
    { "action": "shell", "resource": "jj bookmark rename *", "effect": "allow" },
    { "action": "shell", "resource": "jj bookmark advance *", "effect": "allow" },
    { "action": "shell", "resource": "jj b create *", "effect": "allow" },
    { "action": "shell", "resource": "jj b set *", "effect": "allow" },
    { "action": "shell", "resource": "jj b move *", "effect": "allow" },
    { "action": "shell", "resource": "jj b rename *", "effect": "allow" },
    { "action": "shell", "resource": "jj b advance *", "effect": "allow" },
    { "action": "shell", "resource": "jj file track *", "effect": "allow" },
    { "action": "shell", "resource": "jj git fetch", "effect": "allow" },
    { "action": "shell", "resource": "jj git fetch *", "effect": "allow" },
    { "action": "shell", "resource": "jj git import", "effect": "allow" },
    { "action": "shell", "resource": "jj git import *", "effect": "allow" },
    { "action": "shell", "resource": "jj git export", "effect": "allow" },
    { "action": "shell", "resource": "jj git export *", "effect": "allow" },
    { "action": "shell", "resource": "jj workspace add *", "effect": "allow" },
    { "action": "shell", "resource": "jj --ignore-working-copy *", "effect": "allow" },
    { "action": "shell", "resource": "jj -R * status*", "effect": "allow" },
    { "action": "shell", "resource": "jj -R * st*", "effect": "allow" },
    { "action": "shell", "resource": "jj -R * diff*", "effect": "allow" },
    { "action": "shell", "resource": "jj -R * log*", "effect": "allow" },
    { "action": "shell", "resource": "jj -R * show*", "effect": "allow" },
    { "action": "shell", "resource": "jj -R * bookmark list*", "effect": "allow" },
    { "action": "shell", "resource": "jj -R * workspace list*", "effect": "allow" },

    // wgo inspection, planning, spec checks, and non-destructive workspace setup.
    { "action": "shell", "resource": "wgo --version", "effect": "allow" },
    { "action": "shell", "resource": "wgo version", "effect": "allow" },
    { "action": "shell", "resource": "wgo help", "effect": "allow" },
    { "action": "shell", "resource": "wgo help *", "effect": "allow" },
    { "action": "shell", "resource": "wgo *--help*", "effect": "allow" },
    { "action": "shell", "resource": "wgo .", "effect": "allow" },
    { "action": "shell", "resource": "wgo . *", "effect": "allow" },
    { "action": "shell", "resource": "wgo -C * .", "effect": "allow" },
    { "action": "shell", "resource": "wgo -C * . *", "effect": "allow" },
    { "action": "shell", "resource": "wgo statusline", "effect": "allow" },
    { "action": "shell", "resource": "wgo statusline *", "effect": "allow" },
    { "action": "shell", "resource": "wgo -C * statusline*", "effect": "allow" },
    { "action": "shell", "resource": "wgo status", "effect": "allow" },
    { "action": "shell", "resource": "wgo status *", "effect": "allow" },
    { "action": "shell", "resource": "wgo ls", "effect": "allow" },
    { "action": "shell", "resource": "wgo ls *", "effect": "allow" },
    { "action": "shell", "resource": "wgo pr triage*", "effect": "allow" },
    { "action": "shell", "resource": "wgo plan", "effect": "allow" },
    { "action": "shell", "resource": "wgo plan add *", "effect": "allow" },
    { "action": "shell", "resource": "wgo spec", "effect": "allow" },
    { "action": "shell", "resource": "wgo spec *", "effect": "allow" },
    { "action": "shell", "resource": "wgo doctor", "effect": "allow" },
    { "action": "shell", "resource": "wgo doctor *", "effect": "allow" },
    { "action": "shell", "resource": "wgo agent", "effect": "allow" },
    { "action": "shell", "resource": "wgo agent *", "effect": "allow" },
    { "action": "shell", "resource": "wgo effort", "effect": "allow" },
    { "action": "shell", "resource": "wgo effort *", "effect": "allow" },
    { "action": "shell", "resource": "wgo group", "effect": "allow" },
    { "action": "shell", "resource": "wgo group *", "effect": "allow" },
    { "action": "shell", "resource": "wgo contrib", "effect": "allow" },
    { "action": "shell", "resource": "wgo contrib *", "effect": "allow" },
    { "action": "shell", "resource": "wgo review", "effect": "allow" },
    { "action": "shell", "resource": "wgo review *", "effect": "allow" },
    { "action": "shell", "resource": "wgo to *", "effect": "allow" },
    { "action": "shell", "resource": "wgo add *", "effect": "allow" },
    { "action": "shell", "resource": "wgo join *", "effect": "allow" },
    { "action": "shell", "resource": "wgo rig list*", "effect": "allow" },
    { "action": "shell", "resource": "wgo rig verify*", "effect": "allow" },

    // Last-match guards on mutating/destructive git, jj, and wgo commands.
    { "action": "shell", "resource": "git commit *--no-verify*", "effect": "deny" },
    { "action": "shell", "resource": "git commit *--no-gpg-sign*", "effect": "deny" },
    { "action": "shell", "resource": "git push *", "effect": "ask" },
    { "action": "shell", "resource": "git reset *", "effect": "ask" },
    { "action": "shell", "resource": "git reset *--hard*", "effect": "deny" },
    { "action": "shell", "resource": "git clean *", "effect": "deny" },
    { "action": "shell", "resource": "git restore *", "effect": "ask" },
    { "action": "shell", "resource": "git checkout *", "effect": "ask" },
    { "action": "shell", "resource": "git rebase *", "effect": "ask" },
    { "action": "shell", "resource": "git stash *", "effect": "ask" },
    { "action": "shell", "resource": "jj *git push*", "effect": "ask" },
    { "action": "shell", "resource": "jj *abandon*", "effect": "ask" },
    { "action": "shell", "resource": "jj *restore*", "effect": "ask" },
    { "action": "shell", "resource": "jj *undo*", "effect": "ask" },
    { "action": "shell", "resource": "jj *op restore*", "effect": "ask" },
    { "action": "shell", "resource": "jj *op abandon*", "effect": "ask" },
    { "action": "shell", "resource": "jj *bookmark delete*", "effect": "ask" },
    { "action": "shell", "resource": "jj *workspace forget*", "effect": "ask" },
    { "action": "shell", "resource": "jj *workspace remove*", "effect": "ask" },
    { "action": "shell", "resource": "jj *--ignore-immutable*", "effect": "ask" },
    { "action": "shell", "resource": "wgo clean*", "effect": "ask" },
    { "action": "shell", "resource": "wgo done*", "effect": "ask" },
    { "action": "shell", "resource": "wgo sync*", "effect": "ask" },
    { "action": "shell", "resource": "wgo trunk*", "effect": "ask" },
    { "action": "shell", "resource": "wgo setup*", "effect": "ask" },
    { "action": "shell", "resource": "wgo plan edit*", "effect": "ask" },
    { "action": "shell", "resource": "wgo rig sync*", "effect": "ask" },
    { "action": "shell", "resource": "wgo park*", "effect": "ask" },
    { "action": "shell", "resource": "wgo park *--dry-run*", "effect": "allow" }
  ]
}
```

OpenCode watches `opencode.jsonc` and reloads plugins, commands, and permissions live on save (or run `/reload` inside a session).

### 3. Configure TUI settings (`~/.config/opencode/cli.json`)

Copy or merge [`contrib/opencode/cli.json`](./cli.json) into `~/.config/opencode/cli.json` so the TUI diff viewer defaults to branch diffs (`trunk()..@` via the `jj` VCS provider) and scopes tabs to the current workspace directory:

```bash
cp contrib/opencode/cli.json ~/.config/opencode/cli.json
```

### 4. Install global `jj` + `wgo` instructions (`~/.config/opencode/AGENTS.md`)

Copy or merge [`contrib/opencode/AGENTS.md`](./AGENTS.md) into `~/.config/opencode/AGENTS.md` so every OpenCode session follows `jj` change discipline (~200-line changes, non-interactive `jj split`), keeps main clones on trunk, moves sessions into workspaces via `tools.opencode.session.move`, and reads `spec/<ID>.md` on ticket branches:

```bash
cp contrib/opencode/AGENTS.md ~/.config/opencode/AGENTS.md
```

## Slash commands

| Command | Purpose |
|---|---|
| `/wgo [instructions]` | Show current `wgo`/`jj` workspace snapshot, PRs, Jira ticket, spec, tasks, and active agents across workspaces |
| `/wgo-to [url\|ticket\|branch]` | Create or locate a `jj` workspace with `wgo to` / `wgo add` and move the current OpenCode session into it via `tools.opencode.session.move` |
| `/jj-split [instructions]` | Inspect `@` against the ~200-line change target and describe or non-interactively `jj split` mixed changes |
| `/wgo-doctor [instructions]` | Run `wgo doctor` + `jj status` and list non-destructive commands to resolve stranded work, missing specs, or drifted rigs |
| `/wgo-review [period\|aspects\|focus:<text>]` | Run an end-to-end evidence-backed contribution review via `wgo review` (`collect`, `slice`, `prompt`, `graph`) |
| `/wgo-refresh` *(TUI)* | Force a live PR & Jira cache refresh (`wgo statusline --refresh`) and update the TUI footer status badge |

## Rebuilding the plugin from source

End users do **not** need Bun or Vite installed because `plugins/wgo/gui-experimental.cjs` is prebuilt and committed. When editing files under `contrib/opencode/plugin-src/src/`, rebuild and sync `contrib/opencode/plugins/wgo/` with [Bun](https://bun.sh):

```bash
cd contrib/opencode/plugin-src
bun install --frozen-lockfile
bun run build
bun test
```

`bun run build` runs `tsc --noEmit`, bundles `src/gui.tsx` into `dist/gui-experimental.cjs` via `@opencode/plugin/gui/vite`, and copies `index.ts`, `jj.ts`, `rpc.ts`, `tui.tsx`, and `gui-experimental.cjs` into `../plugins/wgo/`. A Go test (`internal/cmd/opencode_contrib_test.go`) verifies in CI that `plugins/wgo/` stays synchronized with `plugin-src/src/`.

## Verification

Check that OpenCode loaded the `wgo` plugin:

```bash
opencode plugin list
# ID   VERSION  SOURCE
# wgo  local    /Users/you/.config/opencode/plugins/wgo
```

Start or prompt an OpenCode session inside a `jj` workspace and verify session tracking:

```bash
wgo agent status
wgo agent status --json
wgo .
```

Set `resume = "opencode"` under `[dash]` in `~/.wgo/config.toml` to resume
the last workspace conversation, or select an OpenCode agent in the dashboard
to resume its specific session.
