# Security Policy

## Supported Versions

`wgo` is currently in pre-1.0 development. Security fixes are applied to the `main` branch and released in the next tagged version.

## Reporting a Vulnerability

Please **do not** report security vulnerabilities through public GitHub issues.

Instead, report vulnerabilities privately using [GitHub Security Advisories](https://github.com/dmihalcik-virtru/wgo/security/advisories/new) on this repository.

Please include as much of the following as possible:

- A description of the vulnerability and its potential impact
- Steps to reproduce or a minimal proof of concept
- Affected command(s), configuration, or version (`wgo --version`)

We will acknowledge receipt and work with you on triage, a fix, and coordinated disclosure.

## Security Model Notes

When evaluating reports, note `wgo`'s trust boundaries:

- **Loopback web dashboard (`wgo dash`):** Binds to `127.0.0.1` only. Mutating endpoints (`POST /api/action`, `POST /api/ack`) enforce exact `Origin` and `Host` matching, reject CORS, require a per-run 256-bit `X-Wgo-Token` header, accept workspace IDs rather than raw paths, re-validate discovered workspaces under `[discovery] base_dirs` after symlink resolution, and invoke allowlisted argv commands without a shell. Any bypass of these controls is in scope.
- **External CLI execution & arguments:** `wgo` invokes `jj`, `gh` (for token resolution and optional `gh stack link`), and optionally `twg`. Argument injection or unintended command/path traversal driven by untrusted GitHub/Jira/repository metadata (such as branch names, PR titles, or ticket keys) is in scope.
- **Local configuration:** `~/.wgo/config.toml` is treated as trusted local user configuration.
