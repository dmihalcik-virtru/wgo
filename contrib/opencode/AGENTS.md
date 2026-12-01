# Global Instructions (jj + wgo)

## Subagents
- When spawning subagents, default to medium thoroughness/effort unless the delegated task needs deep reasoning (architecture/design, security analysis, hard debugging).

## Primary VCS: Jujutsu (`jj`)
- Always use `jj` (Jujutsu) as the primary VCS whenever a `.jj/` directory is present (including non-colocated secondary workspaces that have no `.git/`):
  - Status: `jj status`
  - Diff: `jj diff` (or `jj diff -r @` for the working-copy change, `jj diff --from 'trunk()' --to @` for the branch diff)
  - History: `jj log`
  - New empty change: `jj new`
  - Describe current change: `jj describe -m "message"`
  - Commit (`describe` + `new` in one step): `jj commit -m "message"`
  - Squash into parent / target: `jj squash` or `jj squash --into <rev> <paths>`
  - Fold fixups automatically into stack ancestors: `jj absorb`
  - Split oversized change non-interactively: `jj split -m "message" <paths>` (always pass explicit `<paths>` and `-m` so no interactive editor opens)
  - Rebase: `jj rebase -d <target>`
  - Bookmarks (Git branches): `jj bookmark list`, `jj bookmark create/set/move/delete <name>`
  - Fetch / Push: `jj git fetch`, `jj git push`
  - Show / Abandon / Restore: `jj show`, `jj abandon`, `jj restore`
- In `jj` there is no staging area — file edits are automatically part of `@`.
- Never run mutating or state-diverging `git` commands (`git add`, `git commit`, `git checkout`, `git switch`, `git branch`, `git worktree`, `git reset`, `git rebase`, `git stash`, `git push`) inside a `jj` repository.

## Change Discipline
- **Describe intent first:** Before editing, set `@`'s purpose with `jj describe -m "<why>"` (run `jj new` first if `@` already holds other work). If the next edit doesn't fit that description, start a separate change.
- **One verified step per change:** When a step's tests pass, run `jj new` before starting the next step. Each TDD red-green-refactor cycle is one change.
- **Separate refactors from behavior changes:** Refactor first in its own change, then implement behavior in a child change.
- **Keep unrelated finds out of `@`:** Put drive-by fixes or typos on their own change off trunk (`jj new 'trunk()'`) or list them for the user at the end.
- **Keep changes small (~200 lines):** Aim for under ~200 changed lines per change (`jj diff --stat -r @`; lockfiles, vendor, and generated code don't count). Split larger mixed changes with `jj split -m "<why>" <paths>`.
- **Rich descriptions:** Explain *why*, *what changed*, and *how it was verified*.
- **One ticket per PR:** If a PR grows past ~400 changed lines, propose splitting into a stack of bookmarked changes.
- **Remote safety:** Creating local changes needs no permission; pushing does. Only push (`jj git push` / `wgo sync`) when asked, and never directly to `main`/`master`/`trunk`.

## Workspace & Context Management (`wgo`)
- **Orient at session start or on request:** Use the `wgo-brief` skill or run `wgo .` to inspect the current workspace, bookmark, Jira/GitHub ticket, spec status, open PRs/CI, `.plan` tasks, and active agents.
- **Keep main clones clean on trunk:** Main clones under `~/Documents/GitHub/mains/` (or `worktree.mains_dir` in `~/.wgo/config.toml`) stay on trunk (`main`/`master`). Do not leave feature work stranded on a main clone's `@`.
  - To start or switch to feature/ticket/PR work, create or locate a `jj` workspace under `~/Documents/GitHub/worktrees/` (or `worktree.worktrees_dir`) with `wgo add <ticket-or-branch>`, `wgo to <url-or-branch>`, or `wgo join <effort>`.
  - After creating or resolving the target workspace directory, move the current OpenCode session into it using Code Mode: `await tools.opencode.session.move({ directory: "<workspace-path>" })`.
  - If you find stranded work on a main clone's `@`, preview relocation with `wgo park --dry-run` and ask the user before running `wgo park`.
- **Multi-agent coordination:** Check `wgo agent status` (or the `agent` field of `wgo .`) when entering a workspace. If another live agent (`claude`, `codex`, `antigravity`, `opencode`) is active on the same bookmark, coordinate with the user rather than editing conflicting commits.
- **Spec-driven work & `.plan`:**
  - When working on a ticket branch (`[A-Z]+-\d+` or `gh-\d+`), check `wgo spec` / `spec/<ID>.md` before coding and treat its Acceptance Criteria as the definition of done.
  - Annotate non-obvious branches with `wgo plan add "<purpose>"` so `~/.plan` stays an accurate journal of why each workspace exists.
  - Run `wgo doctor` to verify workspace, spec, and rig health.
