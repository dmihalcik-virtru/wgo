# Codex harness notes for `wto`

Use these controls when launching Codex CLI against an external or unfamiliar
repository, or when hardening your global `~/.codex/config.toml`.

## Security boundary

Codex CLI's command sandbox uses **OS-level controls** (Seatbelt on
macOS, `bubblewrap`/`bwrap` on Linux and WSL2, native sandbox on Windows). By
default it blocks network access and restricts writes to the active workspace
(or blocks writes entirely in `read-only` mode).

For an unfamiliar checkout, launch Codex inside the authorized isolated
environment selected by the skill. Commands can still read files outside the
workspace, and repo instructions remain untrusted. If isolation is unavailable,
continue remote inspection without launching Codex in the host checkout.

Use a dedicated Codex home and reviewed configuration inside that environment.
Check active user/system rules, hooks, MCP servers, apps, and plugins; enable
only the integrations needed for the task. Project trust does not disable those
global layers. In particular, an existing `allow` rule for `go test` can run
repository code **outside the sandbox without prompting**, even when the
selected sandbox is read-only. Review these allowances before launch; a new
session or a `--sandbox` flag does not clear them.
[Configuration precedence](https://learn.chatgpt.com/docs/config-file/config-basic#configuration-precedence),
[execution rules](https://learn.chatgpt.com/docs/agent-configuration/rules#understand-rule-fields).

## Launch flags for unfamiliar checkouts

Run these commands only inside that isolated environment with the reviewed
configuration. For interactive read-only inspection with approval requests:

```bash
codex --sandbox read-only --ask-for-approval on-request --cd "$workspace"
```

For read-only inspection without approval prompts:

```bash
codex --sandbox read-only --ask-for-approval never --cd "$workspace"
```

`never` preserves the selected sandbox and rejects actions requiring approval;
it does not revoke existing allow rules. Both combinations are documented in
[Codex sandbox and approval combinations](https://learn.chatgpt.com/docs/agent-approvals-security#common-sandbox-and-approval-combinations).

- Use `--sandbox workspace-write --ask-for-approval on-request` only when
  bounded local edits/commands are explicitly authorized inside the selected
  environment.
- Keep sandboxing enabled for this workflow. Do not use
  `--sandbox danger-full-access` or `--dangerously-bypass-approvals-and-sandbox`.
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
  `approval_policy` in active config and CLI overrides) to retain the stricter
  project-derived approvals. Existing execution-policy allow rules still apply.
  The explicit `on-request` and `never` examples above override that derived
  approval policy; the untrusted project's local config exclusion remains.
  With `on-request`, sandbox-permitted commands can run without approval.
  [Approval-policy migration](https://learn.chatgpt.com/docs/agent-approvals-security#migrate-from-the-retired-untrusted-approval-policy).
- Keep `approvals_reviewer = "user"` for unfamiliar repositories rather than
  delegating escalations to `auto_review`.
- Do not use `/cd` to move a host Codex session into an untrusted checkout.
  Start a fresh session inside the selected isolated environment after checking
  its project trust, effective rules, and sandbox mode.
