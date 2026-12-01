/** @jsxImportSource @opentui/solid */
import { createSignal } from "solid-js"
import { Plugin } from "@opencode/plugin/tui"
import { WgoRpc, type WgoStatusResult } from "./rpc.ts"

function formatCompactBadge(status: WgoStatusResult | null): { text: string; tone: "ok" | "warn" | "err" } | null {
  if (!status || !status.inWorkspace) return null
  const ctx = status.context
  const jj = status.jj

  const parts: string[] = []
  let tone: "ok" | "warn" | "err" = "ok"

  if (ctx?.group) {
    parts.push(`wgo:${ctx.group.name} (${ctx.group.workspaces.length} ws)`)
  } else if (ctx?.rig) {
    parts.push(`rig:${ctx.rig.name}${ctx.rig.pin ? `@${ctx.rig.pin}` : ""}`)
  } else {
    const branch = ctx?.branch || (jj?.changeId ? `@${jj.changeId}` : "jj")
    parts.push(branch)
  }

  if (ctx?.ticket) {
    parts.push(ctx.jira_status ? `${ctx.ticket}[${ctx.jira_status}]` : ctx.ticket)
  }

  const pr = ctx?.prs?.[0]
  if (pr) {
    const ci =
      pr.checks.state === "failure"
        ? "✗"
        : pr.checks.state === "pending"
          ? "…"
          : pr.checks.state === "success"
            ? "✓"
            : ""
    parts.push(`#${pr.number}${pr.is_draft ? "(draft)" : ""}${ci}`)
    if (pr.checks.state === "failure" || pr.review_decision === "CHANGES_REQUESTED") tone = "err"
    else if (pr.checks.state === "pending" && tone === "ok") tone = "warn"
  }

  if (jj && jj.changedLines > 200) {
    parts.push(`@${jj.changedLines}L`)
    if (tone === "ok") tone = "warn"
  }

  if (jj?.strandedOnMain) {
    parts.push("stranded@main")
    if (tone === "ok") tone = "warn"
  }

  const hasConflict = status.agents.some((a) => a.conflicts && a.conflicts.length > 0)
  if (hasConflict) {
    parts.push("⚠agent-conflict")
    tone = "err"
  }

  return { text: parts.join(" · "), tone }
}

export default Plugin.define({
  id: "wgo.tui",
  setup(context) {
    const [statusByDir, setStatusByDir] = createSignal<Record<string, WgoStatusResult>>({})

    const activeDir = (sessionID?: string): string => {
      if (sessionID) {
        const sess = context.data.session.get(sessionID)
        if (sess?.location?.directory) return sess.location.directory
      }
      return context.location?.directory ?? context.data.location.default().directory
    }

    const fetchStatus = async (directory: string, refresh = false) => {
      if (!directory) return
      try {
        const res = (await context.client
          .rpc(WgoRpc)
          .status({ directory, refresh }, { location: { directory } })) as unknown as WgoStatusResult
        setStatusByDir((prev) => ({ ...prev, [directory]: res }))
        return res
      } catch {
        return undefined
      }
    }

    const initialDir = activeDir()
    void fetchStatus(initialDir)

    const unsubRpc = context.client.rpc(WgoRpc).events.on("updated", (ev) => {
      const data = ev.data as { directory?: string }
      const dir = data?.directory || ev.location.directory
      if (dir) void fetchStatus(dir)
    })

    const unsubIdle = context.data.on("session.idle", (ev) => {
      const dir = ev.location?.directory ?? activeDir(ev.data.sessionID)
      if (dir) void fetchStatus(dir)
    })

    const unsubMoved = context.data.on("session.moved", (ev) => {
      const dir = ev.data.location.directory
      if (dir) void fetchStatus(dir)
    })

    context.keymap.layer(() => ({
      mode: "global",
      commands: [
        {
          id: "wgo.refresh",
          title: "Refresh wgo PR & Jira status",
          group: "wgo",
          palette: true,
          slash: { name: "wgo-refresh" },
          run: async () => {
            const route = context.ui.router.current()
            const sid = route.type === "session" ? route.sessionID : undefined
            const dir = activeDir(sid)
            context.ui.toast.show({ title: "wgo", message: "Refreshing PR & Jira status…", variant: "info" })
            const updated = await fetchStatus(dir, true)
            context.ui.toast.show({
              title: "wgo",
              message: updated?.line || "wgo status refreshed",
              variant: "success",
            })
          },
        },
      ],
    }))

    const renderBadge = (sessionID?: string) => {
      const dir = activeDir(sessionID)
      const current = statusByDir()[dir]
      if (!current) {
        void fetchStatus(dir)
        return null
      }
      const badge = formatCompactBadge(current)
      if (!badge) return null
      const fg =
        badge.tone === "err"
          ? context.theme.status.error
          : badge.tone === "warn"
            ? context.theme.status.warning
            : context.theme.text.muted
      return <text fg={fg}>{badge.text}</text>
    }

    const stopHomeSlot = context.ui.slot({
      append: "home.footer.status",
      render: () => renderBadge(),
    })

    const stopPromptSlot = context.ui.slot({
      append: "prompt.footer.status",
      render: (input) => renderBadge(input.sessionID),
    })

    return () => {
      stopHomeSlot()
      stopPromptSlot()
      unsubRpc()
      unsubIdle()
      unsubMoved()
    }
  },
})
