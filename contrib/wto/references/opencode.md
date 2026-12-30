# OpenCode V2 harness notes for `wto`

Use these controls when launching OpenCode against an external or unfamiliar
repository, or when hardening your global OpenCode configuration.

## Security boundary

OpenCode V2 has **no built-in OS sandbox**. Its `shell` tool runs with the host
user's full filesystem, process, and network authority, and directory inference
is best-effort. The controls below prevent **untrusted config/prompt loading**
and tighten tool access; they do **not** replace container or VM isolation when
executing untrusted code.

## Launch with project config and prompts disabled

When handing off an unfamiliar checkout (ideally inside an isolated environment,
or for read-only review), recommend launching a private server instance that
skips project-local `AGENTS.md`, `CLAUDE.md`, and `.claude` skills:

```bash
OPENCODE_DISABLE_PROJECT_CONFIG=1 OPENCODE_DISABLE_CLAUDE_CODE=1 opencode --standalone
```

- `--standalone` avoids attaching the session to your shared background service.
- Do **not** use `tools.opencode.session.move` to move a host OpenCode session
  into an untrusted checkout. Moving a session triggers live discovery of
  project `opencode.json(c)`, `.opencode/opencode.json(c)`, and root/nested
  `AGENTS.md` (or `CLAUDE.md`) files as you browse directories.

## Global hardening (`~/.config/opencode/opencode.jsonc`)

Unlike normal settings, OpenCode [`policies`](https://opencode.ai/docs/policies/)
evaluate in reverse precedence (MDM → system → Console → global → project), so a
repository cannot override a global `deny`:

```jsonc
{
  "$schema": "https://opencode.ai/config.json",
  "permissions": [
    { "action": "external_directory", "resource": "*", "effect": "ask" },
    { "action": "shell", "resource": "*", "effect": "ask" },
  ],
  "policies": [
    // Block repo-defined plugins and MCP servers unless explicitly allowlisted
    { "action": "plugin.use", "resource": "*", "effect": "deny" },
    // { "action": "plugin.use", "resource": "<trusted-plugin>", "effect": "allow" },
    { "action": "mcp.use", "resource": "*", "effect": "deny" },
    // { "action": "mcp.use", "resource": "<trusted-mcp>", "effect": "allow" },
    // Hard-deny reading host credentials even if read/shell is otherwise allowed
    { "action": "tool.use", "resource": "read:*/.ssh/*", "effect": "deny" },
    { "action": "tool.use", "resource": "read:*/.aws/*", "effect": "deny" },
  ],
}
```

For read-only inspection, prefer a restricted agent (`plan` or a custom
`reviewer` agent with `edit: * -> deny` and `shell: * -> deny`). Note that
policies do not sandbox plugin code itself—only allowlist plugins you trust.
