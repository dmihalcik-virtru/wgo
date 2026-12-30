# Codex harness notes for `wto`

Use these controls when launching Codex CLI against an external or unfamiliar
repository, or when hardening your global `~/.codex/config.toml`.

## Security boundary

Codex CLI enforces an **OS-level sandbox** on spawned commands (Seatbelt on
macOS, `bubblewrap`/`bwrap` on Linux and WSL2, native sandbox on Windows). By
default it blocks network access and restricts writes to the active workspace
(or blocks writes entirely in `read-only` mode).

However, local OS sandboxing is **not** a full VM or container boundary:
commands may still be able to read host files outside the workspace unless
isolated in a separate user/container environment, and in-repo `AGENTS.md`
instructions remain untrusted data. Use a container or VM when executing
untrusted code with sensitive host data present.

## Launch flags for unfamiliar checkouts

For read-only inspection of an unfamiliar checkout (ideally inside an isolated
environment):

```bash
codex --sandbox read-only --ask-for-approval on-request
```

- Use `--sandbox workspace-write --ask-for-approval on-request` only when
  bounded local edits/commands are explicitly authorized inside the selected
  environment.
- Never use `--sandbox danger-full-access` or `--ask-for-approval never` on
  external or untrusted repositories.
- In an interactive session, use `/permissions` to switch to Read Only and
  `/status` to verify the active sandbox, approval policy, and writable roots.

## Project trust (`~/.codex/config.toml`)

Do **not** mark an external or unfamiliar checkout as trusted. Keeping a
project untrusted in `~/.codex/config.toml` prevents Codex from loading
project-scoped `.codex/` layers (`.codex/config.toml`, `.codex/hooks.json`,
and project rules):

```toml
[projects."/path/to/unfamiliar-checkout"]
trust_level = "untrusted"
```

- Note: Codex no longer supports `approval_policy = "untrusted"` directly.
  Set `trust_level = "untrusted"` on the project entry (and omit an explicit
  `approval_policy` override) to keep stricter approvals and disable
  project-local `.codex/` config and hooks.
- Keep `approvals_reviewer = "user"` for unfamiliar repositories rather than
  delegating escalations to `auto_review`.
- Do not use `/cd` to move an existing trusted Codex session into an untrusted
  checkout without checking its trust level and sandbox mode first.
