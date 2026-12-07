import path from "node:path"
import { Plugin } from "@opencode/plugin"
import {
  configuredWorktreesRoot,
  findJJRoot,
  inspectJJChange,
  isTrackableWgoDir,
  makeJJVcsProvider,
  makeJJWorktreeStrategy,
  readWgoStatus,
  runCommand,
  sendAgentHook,
  warmWgoCache,
} from "./jj.ts"
import { WgoRpc } from "./rpc.ts"

const CHANGE_LINE_LIMIT = Number(process.env.JJ_CHANGE_LINE_LIMIT || 200)
const TOOL_HOOK_THROTTLE_MS = 55_000
const IDLE_SESSION_REAP_MS = 60 * 60 * 1000
const REAP_INTERVAL_MS = 5 * 60 * 1000

interface TrackedSession {
  cwd: string
  lastToolHookAt: number
  lastEditedPath: string
  lastActivityAt: number
  changeSizeWarnedLines: number
  mainGuardSet: boolean
  warmedOnce: boolean
}

function extractEditedFilePath(tool: string, input: unknown, fallbackCwd: string): string | undefined {
  if (!input || typeof input !== "object") return undefined
  const obj = input as Record<string, unknown>
  const normalized = tool.toLowerCase()
  if (normalized !== "edit" && normalized !== "write" && normalized !== "patch" && normalized !== "multiedit") {
    return undefined
  }
  const raw =
    (typeof obj.path === "string" && obj.path) ||
    (typeof obj.filePath === "string" && obj.filePath) ||
    (typeof obj.file_path === "string" && obj.file_path) ||
    ""
  if (!raw) return undefined
  return path.isAbsolute(raw) ? path.normalize(raw) : path.resolve(fallbackCwd, raw)
}

function extractShellWorkdir(tool: string, input: unknown): string | undefined {
  if (tool.toLowerCase() !== "shell" || !input || typeof input !== "object") return undefined
  const obj = input as Record<string, unknown>
  if (typeof obj.workdir === "string" && path.isAbsolute(obj.workdir)) {
    return path.normalize(obj.workdir)
  }
  return undefined
}

export default Plugin.define({
  id: "wgo",
  async setup(ctx) {
    const locationDir = path.resolve(ctx.location.directory)
    const canonicalDir = path.resolve(ctx.location.project.canonical)
    const tracked = new Map<string, TrackedSession>()
    const disposables: Array<() => Promise<void> | void> = []

    if (ctx.options.taskContext === true) {
      // The model context is assembled again after compaction. Inject here so
      // the next request gets fresh context without persisting a chat message.
      const taskContext = await ctx.session.hook("context", async (event) => {
        const result = await runCommand("wgo", ["-C", locationDir, "agent", "context"], { timeoutMs: 3_000 })
          .catch(() => undefined)
        if (result?.code === 0 && result.stdout) {
          event.system.push({ type: "text", text: result.stdout })
        }
      })
      disposables.push(() => taskContext.dispose())
    }

    const getOrCreateSession = (sessionID: string, cwd = locationDir): TrackedSession => {
      let entry = tracked.get(sessionID)
      if (!entry) {
        entry = {
          cwd,
          lastToolHookAt: 0,
          lastEditedPath: "",
          lastActivityAt: Date.now(),
          changeSizeWarnedLines: 0,
          mainGuardSet: false,
          warmedOnce: false,
        }
        tracked.set(sessionID, entry)
      } else {
        entry.lastActivityAt = Date.now()
      }
      return entry
    }

    // 1. Register RPC methods & events for TUI and Desktop GUI.
    const rpcReg = await ctx.rpc.register(WgoRpc, {
      status: async (rawInput, callCtx) => {
        const input = (rawInput ?? {}) as { directory?: string; refresh?: boolean }
        const dir = input.directory ? path.resolve(input.directory) : locationDir
        const status = await readWgoStatus(dir, Boolean(input.refresh), callCtx.signal)
        return status as unknown as Record<string, unknown>
      },
    })
    disposables.push(() => rpcReg.dispose())

    const emitUpdated = (directory: string, sessionID?: string) => {
      void rpcReg.events
        .emit("updated", {
          directory,
          ...(sessionID ? { sessionID } : {}),
        })
        .catch(() => {})
    }

    // 2. Register Jujutsu VCS provider & wgo/jj Worktree strategy when inside a jj repo.
    const hasJJ = Boolean(findJJRoot(locationDir) || findJJRoot(canonicalDir))
    if (hasJJ) {
      const vcsReg = await ctx.vcs.transform((editor) => {
        editor.add(makeJJVcsProvider())
        editor.default.set("jj")
      })
      disposables.push(() => vcsReg.dispose())

      const wtReg = await ctx.worktree.transform((editor) => {
        editor.add(makeJJWorktreeStrategy())
      })
      disposables.push(() => wtReg.dispose())
    }

    type SessionID = Parameters<Plugin.Context["session"]["get"]>[0]["sessionID"]
    // Helper: update dynamic session instruction guardrails (change size + main clone trunk guard).
    const syncJJGuardrails = async (sessionID: SessionID, cwd: string) => {
      const state = getOrCreateSession(sessionID, cwd)
      const summary = await inspectJJChange(cwd)
      if (!summary) return

      // Guardrail A: ~200-line jj change size discipline.
      if (summary.changedLines > CHANGE_LINE_LIMIT) {
        if (
          state.changeSizeWarnedLines === 0 ||
          summary.changedLines >= state.changeSizeWarnedLines + CHANGE_LINE_LIMIT
        ) {
          state.changeSizeWarnedLines = summary.changedLines
          await ctx.session.instructions.entry
            .put({
              sessionID,
              key: "wgo/jj-change-size",
              value:
                `Current jj change (@ ${summary.changeId}) has ${summary.changedLines} changed lines across ${summary.changedFiles} files ` +
                `(above the ~${CHANGE_LINE_LIMIT}-line target, excluding lockfiles and generated code). ` +
                `If @ mixes concerns, split it non-interactively with \`jj split -m "<why>" <paths...>\` (always pass explicit paths and -m) ` +
                `or advance with \`jj new\` before starting the next logical step. If it is one cohesive unit, mention that briefly.`,
            })
            .catch(() => {})
        }
      } else if (state.changeSizeWarnedLines > 0) {
        state.changeSizeWarnedLines = 0
        await ctx.session.instructions.entry.remove({ sessionID, key: "wgo/jj-change-size" }).catch(() => {})
      }

      // Guardrail B: Keep main clones clean on trunk.
      if (summary.strandedOnMain && !state.mainGuardSet) {
        state.mainGuardSet = true
        const worktreesDir = configuredWorktreesRoot()
        await ctx.session.instructions.entry
          .put({
            sessionID,
            key: "wgo/main-clone-guard",
            value:
              `Notice: This session is inside a main jj clone (${cwd}) and @ (${summary.changeId}) now has work off trunk. ` +
              `Main clones should stay on trunk — feature work belongs in a jj workspace under ${worktreesDir} ` +
              `(via \`wgo add\`, \`wgo to\`, or \`wgo park --dry-run\` + \`tools.opencode.session.move\`).`,
          })
          .catch(() => {})
      } else if (!summary.strandedOnMain && state.mainGuardSet) {
        state.mainGuardSet = false
        await ctx.session.instructions.entry.remove({ sessionID, key: "wgo/main-clone-guard" }).catch(() => {})
      }
    }

    // 3. Prompt admission hook -> mark session working + warm wgo PR/Jira cache in background.
    const promptHook = await ctx.session.hook("prompt", (event) => {
      const state = getOrCreateSession(event.sessionID, locationDir)
      void sendAgentHook("UserPromptSubmit", event.sessionID, state.cwd).then(() => {
        emitUpdated(state.cwd, event.sessionID)
      })
      if (!state.warmedOnce && isTrackableWgoDir(state.cwd)) {
        state.warmedOnce = true
        void warmWgoCache(state.cwd).then((didWarm) => {
          if (didWarm) emitUpdated(state.cwd, event.sessionID)
        })
      }
    })
    disposables.push(() => promptHook.dispose())

    // 4. Tool completion hook -> track Focus on file edits, refresh UI & jj guardrails.
    const toolAfterHook = await ctx.tool.hook("execute.after", (event) => {
      const state = getOrCreateSession(event.sessionID, locationDir)
      const shellDir = extractShellWorkdir(event.tool, event.input)
      if (shellDir) state.cwd = shellDir

      const editedPath = extractEditedFilePath(event.tool, event.input, state.cwd)
      const now = Date.now()
      const focusChanged = Boolean(editedPath && editedPath !== state.lastEditedPath)

      if (focusChanged || now - state.lastToolHookAt >= TOOL_HOOK_THROTTLE_MS) {
        state.lastToolHookAt = now
        if (editedPath) state.lastEditedPath = editedPath
        void sendAgentHook("PostToolUse", event.sessionID, state.cwd, editedPath, event.tool)
      }

      const toolLower = event.tool.toLowerCase()
      if (editedPath || toolLower === "shell") {
        void syncJJGuardrails(event.sessionID, state.cwd)
        emitUpdated(state.cwd, event.sessionID)
      }
    })
    disposables.push(() => toolAfterHook.dispose())

    // 5. Session idle hook -> mark session waiting, warm cache, check guardrails.
    const idleHook = await ctx.session.hook("experimental.idle", (event) => {
      if (event.background.length > 0) return
      const state = getOrCreateSession(event.sessionID, locationDir)
      void sendAgentHook("Stop", event.sessionID, state.cwd).then(() => {
        emitUpdated(state.cwd, event.sessionID)
      })
      void syncJJGuardrails(event.sessionID, state.cwd)
      void warmWgoCache(state.cwd).then((didWarm) => {
        if (didWarm) emitUpdated(state.cwd, event.sessionID)
      })
    })
    disposables.push(() => idleHook.dispose())

    // 6. Subscribe to server lifecycle events for this location.
    const eventAbort = new AbortController()
    disposables.push(() => eventAbort.abort())

    void (async () => {
      try {
        for await (const event of ctx.event.subscribe({
          types: [
            "session.created",
            "session.execution.started",
            "session.execution.interrupted",
            "session.execution.failed",
            "session.moved",
            "session.archived",
            "session.deleted",
            "permission.asked",
            "form.created",
          ],
          signal: eventAbort.signal,
        })) {
          const evDir = event.location?.directory ? path.resolve(event.location.directory) : ""
          const matchesLocation = evDir === locationDir

          switch (event.type) {
            case "session.created": {
              if (!matchesLocation || event.data.parentID) break
              const dir = path.resolve(event.data.location.directory)
              const state = getOrCreateSession(event.data.sessionID, dir)
              void sendAgentHook("SessionStart", event.data.sessionID, state.cwd)
              if (!state.warmedOnce && isTrackableWgoDir(dir)) {
                state.warmedOnce = true
                void warmWgoCache(dir).then((didWarm) => {
                  if (didWarm) emitUpdated(dir, event.data.sessionID)
                })
              }
              break
            }
            case "session.execution.started": {
              if (!matchesLocation) break
              const state = getOrCreateSession(event.data.sessionID, locationDir)
              void sendAgentHook("UserPromptSubmit", event.data.sessionID, state.cwd)
              break
            }
            case "session.execution.interrupted": {
              if (!matchesLocation) break
              const state = getOrCreateSession(event.data.sessionID, locationDir)
              void sendAgentHook("Interrupt", event.data.sessionID, state.cwd).then(() => {
                emitUpdated(state.cwd, event.data.sessionID)
              })
              break
            }
            case "session.execution.failed": {
              if (!matchesLocation) break
              const state = getOrCreateSession(event.data.sessionID, locationDir)
              void sendAgentHook("Stop", event.data.sessionID, state.cwd).then(() => {
                emitUpdated(state.cwd, event.data.sessionID)
              })
              break
            }
            case "permission.asked": {
              if (!matchesLocation) break
              const sid = event.data.sessionID
              const state = getOrCreateSession(sid, locationDir)
              void sendAgentHook("Notification", sid, state.cwd).then(() => {
                emitUpdated(state.cwd, sid)
              })
              break
            }
            case "form.created": {
              if (!matchesLocation) break
              const sid = event.data.form.sessionID
              if (!sid) break
              const state = getOrCreateSession(sid, locationDir)
              void sendAgentHook("Notification", sid, state.cwd).then(() => {
                emitUpdated(state.cwd, sid)
              })
              break
            }
            case "session.moved": {
              const newDir = path.resolve(event.data.location.directory)
              if (newDir === locationDir) {
                const state = getOrCreateSession(event.data.sessionID, newDir)
                state.cwd = newDir
                void sendAgentHook("SessionStart", event.data.sessionID, newDir).then(() => {
                  emitUpdated(newDir, event.data.sessionID)
                })
                void warmWgoCache(newDir).then((didWarm) => {
                  if (didWarm) emitUpdated(newDir, event.data.sessionID)
                })
              } else if (tracked.has(event.data.sessionID)) {
                tracked.delete(event.data.sessionID)
              }
              break
            }
            case "session.archived":
            case "session.deleted": {
              if (!matchesLocation && !tracked.has(event.data.sessionID)) break
              const prev = tracked.get(event.data.sessionID)
              tracked.delete(event.data.sessionID)
              void sendAgentHook("SessionEnd", event.data.sessionID, prev?.cwd ?? locationDir).then(() => {
                emitUpdated(prev?.cwd ?? locationDir, event.data.sessionID)
              })
              break
            }
          }
        }
      } catch {}
    })()

    // 7. Reap quiet sessions after 60m so the long-lived opencode service daemon
    // never keeps closed/abandoned tabs pinned in `wgo agent status` forever.
    const reaper = setInterval(() => {
      const cutoff = Date.now() - IDLE_SESSION_REAP_MS
      for (const [sessionID, state] of tracked) {
        if (state.lastActivityAt < cutoff) {
          tracked.delete(sessionID)
          void sendAgentHook("SessionEnd", sessionID, state.cwd)
        }
      }
    }, REAP_INTERVAL_MS)
    reaper.unref?.()
    disposables.push(() => clearInterval(reaper))

    return async () => {
      for (const dispose of disposables.reverse()) {
        await dispose()
      }
    }
  },
})
