import { createStore } from "solid-js/store"
import {
  Command,
  ComposerPill,
  createKeyed,
  Plugin,
  type ComposerPillRow,
  type ComposerPillTone,
} from "@opencode/plugin/gui"
import { WgoRpc, type WgoStatusResult } from "./rpc.ts"

const WGO_ICON = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none">
  <circle cx="5" cy="4.5" r="2" stroke="currentColor" stroke-width="1.4" />
  <circle cx="11" cy="11.5" r="2" stroke="currentColor" stroke-width="1.4" />
  <circle cx="5" cy="11.5" r="2" stroke="currentColor" stroke-width="1.4" />
  <path d="M5 6.5v3M7 4.5h2a2 2 0 0 1 2 2v3" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" />
</svg>`

export default Plugin.define({
  icons: {
    wgo: WGO_ICON,
  },
  i18n: {
    en: {
      "pill.title": "wgo Workspace Context",
      "command.refresh": "Refresh wgo PR & Jira Status",
      "command.reveal": "Reveal jj Workspace in File Manager",
    },
  },
  setup(ctx) {
    const [byDir, setByDir] = createStore<Record<string, WgoStatusResult | undefined>>({})

    const loadStatus = async (directory: string, refresh = false) => {
      if (!directory) return
      try {
        const res = (await ctx.client
          .rpc(WgoRpc)
          .status({ directory, refresh }, { location: { directory } })) as unknown as WgoStatusResult
        setByDir(directory, res)
      } catch {}
    }

    // Load status whenever the routed session's workspace directory changes,
    // and subscribe to live server updates for that directory.
    createKeyed(
      () => ctx.sessions.current()?.directory,
      (directory) => {
        void loadStatus(directory, false)
        const stop = ctx.client.rpc(WgoRpc).events.on("updated", (ev) => {
          const data = ev.data as { directory?: string }
          if (!data?.directory || data.directory === directory || ev.location.directory === directory) {
            void loadStatus(directory, false)
          }
        })
        return () => stop()
      },
    )

    ctx.add(
      Command,
      (): Command => ({
        id: "refresh",
        title: ctx.t("command.refresh"),
        keywords: "wgo jj pr jira status refresh",
        section: "session",
        enabled: Boolean(ctx.sessions.current()?.directory),
        run: async () => {
          const dir = ctx.sessions.current()?.directory
          if (dir) await loadStatus(dir, true)
        },
      }),
    )

    ctx.add(
      Command,
      (): Command => ({
        id: "reveal",
        title: ctx.t("command.reveal"),
        keywords: "wgo jj workspace folder file manager reveal",
        section: "session",
        enabled: Boolean(ctx.desktop && ctx.sessions.current()?.directory),
        run: async () => {
          const dir = ctx.sessions.current()?.directory
          if (dir && ctx.desktop) await ctx.desktop.reveal(dir)
        },
      }),
    )

    ctx.add(ComposerPill, {
      id: "context",
      order: 10,
      show: (input) => {
        const dir = input.session.directory
        const status = byDir[dir]
        if (!status) {
          void loadStatus(dir, false)
          return undefined
        }
        if (!status.inWorkspace) return undefined

        const wctx = status.context
        const jj = status.jj
        const labelParts: string[] = []
        let tone: ComposerPillTone | undefined

        if (wctx?.group) {
          labelParts.push(`${wctx.group.name} (${wctx.group.workspaces.length} ws)`)
        } else if (wctx?.rig) {
          labelParts.push(`rig:${wctx.rig.name}${wctx.rig.pin ? `@${wctx.rig.pin}` : ""}`)
        } else {
          labelParts.push(wctx?.branch || (jj?.changeId ? `@${jj.changeId}` : "jj"))
        }

        if (wctx?.ticket) {
          labelParts.push(wctx.ticket)
        }

        const prs = wctx?.prs ?? []
        if (prs.length > 0) {
          const first = prs[0]!
          const checkGlyph =
            first.checks.state === "failure"
              ? "✗"
              : first.checks.state === "pending"
                ? "…"
                : first.checks.state === "success"
                  ? "✓"
                  : ""
          labelParts.push(`#${first.number}${checkGlyph}`)
          if (prs.some((p) => p.checks.state === "failure" || p.review_decision === "CHANGES_REQUESTED")) {
            tone = "danger"
          } else if (prs.some((p) => p.checks.state === "pending")) {
            tone = "warning"
          } else if (prs.every((p) => p.checks.state === "success")) {
            tone = "success"
          }
        }

        if (jj && jj.changedLines > 200) {
          labelParts.push(`${jj.changedLines}L`)
          if (!tone || tone === "success") tone = "warning"
        }

        if (jj?.strandedOnMain) {
          labelParts.push("stranded@main")
          if (!tone || tone === "success") tone = "warning"
        }

        const conflictingAgents = status.agents.filter((a) => a.conflicts && a.conflicts.length > 0)
        if (conflictingAgents.length > 0) {
          labelParts.push("conflict")
          tone = "danger"
        }

        const rows: ComposerPillRow[] = []

        if (wctx?.branch_url) {
          const branchUrl = wctx.branch_url
          rows.push({
            id: "branch",
            icon: "branch",
            label: wctx.branch || "Current bookmark",
            detail: wctx.repo,
            run: () => ctx.system.openExternal(branchUrl),
          })
        } else if (jj) {
          rows.push({
            id: "change",
            icon: "branch",
            label: `@ ${jj.changeId}${jj.description ? ` — ${jj.description}` : " (no description)"}`,
            tone: jj.changedLines > 200 || jj.strandedOnMain ? "warning" : undefined,
            detail: jj.empty ? "empty" : `${jj.changedLines}L / ${jj.changedFiles}f`,
          })
        }

        if (wctx?.ticket) {
          const ticketUrl = wctx.ticket_url
          rows.push({
            id: "ticket",
            icon: "task",
            label: `Ticket ${wctx.ticket}`,
            detail: wctx.jira_status || undefined,
            run: ticketUrl ? () => ctx.system.openExternal(ticketUrl) : undefined,
          })
        }

        for (const pr of prs) {
          const prTone: ComposerPillTone | undefined =
            pr.checks.state === "failure" || pr.review_decision === "CHANGES_REQUESTED"
              ? "danger"
              : pr.checks.state === "pending"
                ? "warning"
                : pr.checks.state === "success"
                  ? "success"
                  : undefined
          rows.push({
            id: `pr-${pr.number}`,
            icon: pr.checks.state === "failure" ? "circle-x" : "github",
            tone: prTone,
            label: `PR #${pr.number}: ${pr.title}`,
            detail: pr.is_draft
              ? "draft"
              : pr.review_decision === "APPROVED"
                ? "approved"
                : `${pr.checks.passed}/${pr.checks.total} checks`,
            run: () => ctx.system.openExternal(pr.url),
          })
          if (pr.checks.state === "failure" && pr.checks.url) {
            const checkUrl = pr.checks.url
            rows.push({
              id: `pr-checks-${pr.number}`,
              icon: "warning",
              tone: "danger",
              label: `Open failing CI check for #${pr.number}`,
              detail: `${pr.checks.failed} failed`,
              run: () => ctx.system.openExternal(checkUrl),
            })
          }
        }

        if (wctx?.spec) {
          const specPath = wctx.spec.path
          rows.push({
            id: "spec",
            icon: "file-document",
            label: `Spec: ${specPath}`,
            detail: wctx.spec.status || wctx.spec.updated,
            run: () => {
              ctx.links.open({
                href: specPath,
                exact: true,
                session: input.session,
              })
            },
          })
        } else if (wctx?.spec_missing && wctx.ticket) {
          rows.push({
            id: "spec-missing",
            icon: "circle-exclamation",
            tone: "warning",
            label: `Missing spec for ${wctx.ticket}`,
            detail: `spec/${wctx.ticket}.md`,
          })
        }

        if (jj && jj.changedLines > 200) {
          rows.push({
            id: "jj-size",
            icon: "split",
            tone: "warning",
            label: `@ has ${jj.changedLines} changed lines (>200 target)`,
            detail: "Run /jj-split",
          })
        }

        if (jj?.strandedOnMain) {
          rows.push({
            id: "stranded-main",
            icon: "warning",
            tone: "warning",
            label: "Work stranded on main clone @",
            detail: "Run wgo park",
          })
        }

        for (const ag of status.agents) {
          const conflict = Boolean(ag.conflicts && ag.conflicts.length > 0)
          rows.push({
            id: `agent-${ag.id}`,
            icon: conflict ? "warning" : "status",
            tone: conflict ? "danger" : undefined,
            label: `Agent: ${ag.tool} (${ag.status})`,
            detail: conflict ? `conflict w/ ${ag.conflicts!.join(", ")}` : ag.id.slice(0, 14),
          })
        }

        if (ctx.desktop) {
          rows.push({
            id: "reveal",
            icon: "folder",
            label: "Reveal workspace in file manager",
            detail: status.workspaceRoot.split("/").slice(-2).join("/"),
            run: () => {
              void ctx.desktop?.reveal(status.workspaceRoot)
            },
          })
        }

        rows.push({
          id: "refresh",
          icon: "refresh",
          label: "Refresh PR & Jira status",
          detail: "wgo --refresh",
          run: () => {
            void loadStatus(dir, true)
          },
        })

        return {
          icon: ctx.icons.wgo,
          label: labelParts.join(" · "),
          tone,
          title: ctx.t("pill.title"),
          rows,
        }
      },
    })
  },
})
