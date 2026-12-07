# Claude Code hooks for `wgo agent`

`wgo agent hook <event>` keeps a Claude Code session's `wgo` agent session
accurate: it is created on the first event, marked **working** while Claude
uses tools, **waiting** when Claude stops for input, and removed when the
session ends. Several Claude sessions in one workspace each get their own
entry, keyed by Claude's `session_id`.

## Configuration

Add this to `~/.claude/settings.json` (all projects) or a project's
`.claude/settings.json`, merging with any `hooks` you already have:

```json
{
  "hooks": {
    "SessionStart": [
      { "hooks": [{ "type": "command", "command": "wgo agent hook SessionStart", "timeout": 10 }] }
    ],
    "UserPromptSubmit": [
      { "hooks": [{ "type": "command", "command": "wgo agent hook UserPromptSubmit", "timeout": 10 }] }
    ],
    "PostToolUse": [
      { "matcher": "*", "hooks": [{ "type": "command", "command": "wgo agent hook PostToolUse", "timeout": 10 }] }
    ],
    "Notification": [
      { "hooks": [{ "type": "command", "command": "wgo agent hook Notification", "timeout": 10 }] }
    ],
    "Stop": [
      { "hooks": [{ "type": "command", "command": "wgo agent hook Stop", "timeout": 10 }] }
    ],
    "SessionEnd": [
      { "hooks": [{ "type": "command", "command": "wgo agent hook SessionEnd", "timeout": 10 }] }
    ]
  }
}
```

The minimum useful set is `PostToolUse`, `Stop` and `SessionEnd`; the others
make the status more precise.

| Event | Effect |
|---|---|
| `SessionStart`, `Stop`, `Notification` | waiting for input |
| `UserPromptSubmit`, `PreToolUse`, `PostToolUse`, `SubagentStop` | working |
| `SessionEnd` | session removed |
| anything else | activity refreshed, status unchanged |

`SessionStart`, `UserPromptSubmit` and `Stop` also re-read the workspace and
bookmark from the payload's `cwd`. `PostToolUse` only refreshes activity, and
repeated events with no status change within 60 seconds skip the write, so the
per-tool cost stays small. `SessionStart` with source `compact` leaves tracking
unchanged.

## Optional task context

Add this group to the `hooks.SessionStart` array in your Claude Code settings
to give Claude fresh workspace, effort, plan, spec, and pending task context
when it starts, resumes, or compacts. This also works without session tracking.

```json
{
  "hooks": [
    { "type": "command", "command": "wgo agent context --session-start", "timeout": 8 }
  ]
}
```

The command reads only local data and returns up to 4 KiB of hook JSON. Preview
the context with `wgo agent context`.

## How it works and why it is safe

- **Hook data stays on stdin.** The command line is fixed; Claude Code's JSON
  is decoded from stdin. Tracking uses `session_id`, `cwd`, `hook_event_name`,
  and `source`, plus `tool_name` and the absolute file path in `tool_input` for file
  edits (`Edit`, `MultiEdit`, `Write`, `NotebookEdit`). That path is only
  compared with the session's folder and checked for a `.jj` directory above
  it. Nothing from the payload is placed on a command line or handed to a
  shell. Session IDs are restricted to `[A-Za-z0-9._:-]`.
- **Quiet output.** The hook prints nothing on stdout except the warning
  below, and that only as a JSON `systemMessage`, which Claude Code shows you
  but not Claude. Plain text would be added to the conversation on
  `SessionStart` and `UserPromptSubmit`.
- **It never breaks your session.** Malformed JSON, a missing or invalid
  `session_id`, or no event exits non-zero, which Claude Code shows as a
  non-blocking hook error. Everything else exits 0. A `cwd` outside a jj
  workspace, other than a folder of workspaces (below), is skipped silently
  (run with `WGO_DEBUG=1` to see it). A state
  file wgo cannot read or write, such as one from a newer wgo, or a workspace
  jj fails on, such as when `jj` is not on Claude Code's `PATH`, means
  sessions are not being tracked, so it is shown as a warning on the next
  `PostToolUse` or `UserPromptSubmit` (Claude Code drops a hook's
  `systemMessage` on the other events, and never shows stderr from a hook
  that exits 0). The same problem is repeated at most once an hour across
  all your sessions, tracked in `~/.wgo/agent-hook-warning.json`; a jj
  failure counts as one problem whichever workspace it happens in (a jj
  timeout and a busy state file are each their own problem).
- **It never holds up your prompt for long.** Claude Code waits for
  `UserPromptSubmit` before sending your prompt and for `Stop` before ending
  the turn. The hook's jj calls share a 2-second budget, and its wait for
  another wgo to release `~/.wgo/state.json` also gives up after 2 seconds.
  If either gives up, that event's update is skipped, with a warning: a
  session wgo already tracks keeps its recorded workspace if jj is slow, and
  the next event records the session's current status. `SessionEnd` is never
  retried, so it waits up to 8 seconds for the state file; if even that runs
  out, the session stays listed until wgo sees Claude has exited. The jj
  calls use `--ignore-working-copy`, so the hook never snapshots your working
  copy or competes with the agent's own jj commands for its lock. Keep the
  `timeout` at 10 or more: that leaves room for jj to exit cleanly when it is
  interrupted.
- **Liveness without timers.** wgo walks up from the hook's parent process to
  the `claude` process and records its PID and start time; it does this on
  each event until the process is found, and again when the recorded one has
  exited (`claude --resume` keeps the session but starts a new process). While
  that process is running, the session stays listed however long Claude works
  quietly. After 10 quiet minutes, a session whose process has exited, or
  whose PID now belongs to a different process (the start time no longer
  matches), is removed. A session with no recorded process, or one whose
  process cannot be checked, is shown as *uncertain* rather than deleted; it
  is removed after 24 hours, by `SessionEnd`, or by `wgo agent stop`.

## Starting in a folder of workspaces

`wgo add` with several repos and `wgo rig` both write a `CLAUDE.md` in a folder
that holds jj workspaces without being one, so Claude Code is often started
there. A `cwd` like that, one whose subfolders (or, in a rig, whose `src/`
subfolders) are jj workspaces, records the session on the folder itself. It
has no repository or bookmark of its own, and `wgo statusline` run there
summarizes each workspace instead.

When Claude edits a file in one of those workspaces, `PostToolUse` records that
workspace's repository and bookmark on the session (`wgo agent status` notes
`editing in <workspace>`), so it is flagged when another session works on the
same bookmark. Later events from the folder keep them, and re-read the
bookmark; a session that moves into a workspace records that one directly.

## Alongside the statusline

If `contrib/statusline.sh` (or `wgo .`) also runs inside Claude Code, its
heartbeat refreshes the hook-managed session for the same workspace instead of
adding a second one, and never overwrites the status the hooks set. With
several sessions there, it refreshes the one recording the Claude process it
runs under; it never refreshes a session whose process has exited or belongs
to another running Claude, so a crashed session still expires. Without hooks,
the statusline keeps a single *inferred* session per workspace, which expires
10 minutes after the statusline stops rendering. That session records the
Claude process it belongs to, so a Claude without hooks working next to one
with hooks keeps its entry: the other Claude's hooks and statusline leave it
alone.

## Mixed wgo versions

Hooks run whichever `wgo` is first on Claude Code's `PATH`. A `wgo` that finds
state written by a newer version refuses to write it and asks you to upgrade.
Builds from before session IDs (state version 2) predate that guard, so state
version 3 stores agent sessions as a JSON array, which those builds cannot
parse: they fail with `failed to parse state file: ... cannot unmarshal array`
and leave the file alone. If you see that error, an old binary is shadowing
the current one; find it with `which -a wgo`.

## Checking it

```bash
wgo agent status          # every session, with liveness and conflicts
wgo agent status --json   # the same, machine-readable
```

To try the hook by hand without Claude Code:

```bash
printf '%s' '{"session_id":"test-1","hook_event_name":"PostToolUse","cwd":"'"$PWD"'"}' \
  | wgo agent hook PostToolUse
wgo agent status
wgo agent stop --session test-1
```

## Other agents and scripts

Tools without Claude Code-style hooks can manage sessions explicitly:

```bash
id=$(wgo agent start codex --theme gh-72 --json | jq -r .id)
wgo agent heartbeat --session "$id" --status waiting
wgo agent stop --session "$id"
```

Pass `--pid` to `wgo agent start` when the tool can report its own process ID.
