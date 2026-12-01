import { spawn } from "node:child_process"
import { existsSync, readdirSync, readFileSync, realpathSync, statSync } from "node:fs"
import { mkdir, rm } from "node:fs/promises"
import { homedir } from "node:os"
import path from "node:path"
import { Vcs, Worktree, type Plugin } from "@opencode/plugin"
import type { JJChangeSummary, WgoAgentEntry, WgoContext, WgoStatusResult } from "./rpc.ts"

type VcsEditor = Parameters<Parameters<Plugin.Context["vcs"]["transform"]>[0]>[0]
type VcsDefinition = Parameters<VcsEditor["add"]>[0]
type VcsScope = Parameters<VcsDefinition["info"]>[0]
type VcsBranchesInput = Parameters<VcsDefinition["branches"]>[0]
type VcsDiffInput = Parameters<VcsDefinition["diff"]>[0]
type FileDiffInfo = Awaited<ReturnType<VcsDefinition["diff"]>>[number]

type WorktreeEditor = Parameters<Parameters<Plugin.Context["worktree"]["transform"]>[0]>[0]
type WorktreeDefinition = Parameters<WorktreeEditor["add"]>[0]

const HOME = homedir()
const EXTRA_PATH = [
  path.join(HOME, ".local", "bin"),
  path.join(HOME, "go", "bin"),
  "/opt/homebrew/bin",
  "/usr/local/bin",
]

export function execEnv(extra?: Record<string, string | undefined>): NodeJS.ProcessEnv {
  const current = process.env.PATH ?? ""
  const parts = current.split(path.delimiter).filter(Boolean)
  for (const dir of EXTRA_PATH) {
    if (!parts.includes(dir)) parts.unshift(dir)
  }
  return {
    ...process.env,
    ...extra,
    PATH: parts.join(path.delimiter),
  }
}

export interface ExecResult {
  code: number
  stdout: string
  stderr: string
}

export function runCommand(
  cmd: string,
  args: readonly string[],
  opts: {
    cwd?: string
    stdin?: string
    timeoutMs?: number
    signal?: AbortSignal
    env?: Record<string, string | undefined>
  } = {},
): Promise<ExecResult> {
  return new Promise((resolve) => {
    const timeoutMs = opts.timeoutMs ?? 8_000
    let settled = false
    const finish = (res: ExecResult) => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      resolve(res)
    }

    let child: ReturnType<typeof spawn>
    try {
      child = spawn(cmd, args, {
        cwd: opts.cwd && existsSync(opts.cwd) ? opts.cwd : HOME,
        env: execEnv(opts.env),
        stdio: ["pipe", "pipe", "pipe"],
        signal: opts.signal,
      })
    } catch (err) {
      finish({ code: 1, stdout: "", stderr: String(err) })
      return
    }

    const outChunks: Buffer[] = []
    const errChunks: Buffer[] = []
    let outBytes = 0
    const maxBytes = 4 * 1024 * 1024

    child.stdout?.on("data", (chunk: Buffer) => {
      if (outBytes < maxBytes) {
        outChunks.push(chunk)
        outBytes += chunk.length
      }
    })
    child.stderr?.on("data", (chunk: Buffer) => {
      if (errChunks.length < 64) errChunks.push(chunk)
    })

    const timer = setTimeout(() => {
      try {
        child.kill("SIGTERM")
      } catch {}
      finish({
        code: 124,
        stdout: Buffer.concat(outChunks).toString("utf8"),
        stderr: "timed out",
      })
    }, timeoutMs)

    child.on("error", (err) => {
      finish({
        code: 1,
        stdout: Buffer.concat(outChunks).toString("utf8"),
        stderr: err.message,
      })
    })

    child.on("close", (code) => {
      finish({
        code: code ?? 1,
        stdout: Buffer.concat(outChunks).toString("utf8"),
        stderr: Buffer.concat(errChunks).toString("utf8"),
      })
    })

    if (opts.stdin !== undefined) {
      child.stdin?.write(opts.stdin)
    }
    child.stdin?.end()
  })
}

export function findJJRoot(startDir: string): string | null {
  if (!startDir) return null
  let dir = path.resolve(startDir)
  while (true) {
    try {
      const st = statSync(path.join(dir, ".jj"))
      if (st.isDirectory()) return dir
    } catch {}
    const parent = path.dirname(dir)
    if (parent === dir) return null
    dir = parent
  }
}

export function isWorkspaceGroupDir(dir: string): boolean {
  try {
    const entries = readdirSync(dir, { withFileTypes: true })
    for (const entry of entries) {
      if (!entry.isDirectory() || entry.name.startsWith(".")) continue
      const child = path.join(dir, entry.name)
      try {
        if (statSync(path.join(child, ".jj")).isDirectory()) return true
      } catch {}
      if (entry.name === "src") {
        try {
          for (const sub of readdirSync(child, { withFileTypes: true })) {
            if (sub.isDirectory() && existsSync(path.join(child, sub.name, ".jj"))) return true
          }
        } catch {}
      }
    }
  } catch {}
  return false
}

export function isTrackableWgoDir(dir: string): boolean {
  return findJJRoot(dir) !== null || isWorkspaceGroupDir(dir)
}

export async function sendAgentHook(
  event: "SessionStart" | "UserPromptSubmit" | "PostToolUse" | "Notification" | "Interrupt" | "Stop" | "SessionEnd",
  sessionID: string,
  cwd: string,
  editedFilePath?: string,
  editTool?: string,
): Promise<void> {
  if (!sessionID) return
  if (event !== "SessionEnd" && !isTrackableWgoDir(cwd)) return

  const payload: Record<string, unknown> = {
    session_id: sessionID,
    hook_event_name: event,
    cwd,
  }
  if (editedFilePath && path.isAbsolute(editedFilePath)) {
    payload.tool_name = (editTool || "edit").toLowerCase()
    payload.tool_input = { path: editedFilePath }
  }

  await runCommand("wgo", ["agent", "hook", event, "--tool", "opencode"], {
    cwd,
    stdin: JSON.stringify(payload),
    timeoutMs: 6_000,
  })
}

const lastWarmByDir = new Map<string, number>()
const inFlightWarm = new Set<string>()
const WARM_TTL_MS = 90_000

export async function warmWgoCache(cwd: string, force = false): Promise<boolean> {
  const target = findJJRoot(cwd) ?? (isWorkspaceGroupDir(cwd) ? cwd : null)
  if (!target) return false
  const now = Date.now()
  if (!force) {
    const prev = lastWarmByDir.get(target) ?? 0
    if (now - prev < WARM_TTL_MS || inFlightWarm.has(target)) return false
  }
  inFlightWarm.add(target)
  lastWarmByDir.set(target, now)
  try {
    const res = await runCommand("wgo", ["statusline", "--refresh", "--no-color", "-C", target], {
      cwd: target,
      timeoutMs: 15_000,
      env: { OPENCODE: "", OPENCODE_SESSION_ID: "" },
    })
    return res.code === 0
  } finally {
    inFlightWarm.delete(target)
  }
}

const GENERATED_SKIP_RE =
  /(^|\/)(vendor|node_modules|generated|dist)\/|(\.lock|go\.sum|package-lock\.json|pnpm-lock\.yaml|bun\.lock|bun\.lockb|\.pb\.go|_pb2\.py|\.min\.js|\.snap)$|[._]gen(erated)?\./

export function countFilteredDiffStats(gitDiff: string): { changedLines: number; changedFiles: number } {
  let skip = false
  let inHunk = false
  let changedLines = 0
  const files = new Set<string>()
  let currentFile = ""

  for (const line of gitDiff.split("\n")) {
    if (line.startsWith("diff --git ")) {
      const parts = line.split(" ")
      const last = parts[parts.length - 1] ?? ""
      currentFile = last.replace(/^b\//, "")
      inHunk = false
      skip = GENERATED_SKIP_RE.test(currentFile)
      continue
    }
    if (line.startsWith("@@")) {
      inHunk = true
      continue
    }
    if (inHunk && !skip && (line.startsWith("+") || line.startsWith("-"))) {
      changedLines++
      if (currentFile) files.add(currentFile)
    }
  }

  return { changedLines, changedFiles: files.size }
}

export async function inspectJJChange(cwd: string, signal?: AbortSignal): Promise<JJChangeSummary | null> {
  const wsRoot = findJJRoot(cwd)
  if (!wsRoot) return null

  const [metaRes, diffRes] = await Promise.all([
    runCommand(
      "jj",
      [
        "--ignore-working-copy",
        "-R",
        wsRoot,
        "log",
        "-r",
        "@",
        "--no-graph",
        "-T",
        'change_id.shortest(8) ++ "\\t" ++ if(empty, "true", "false") ++ "\\t" ++ description.first_line()',
      ],
      { cwd: wsRoot, timeoutMs: 3_000, signal },
    ),
    runCommand("jj", ["--ignore-working-copy", "-R", wsRoot, "diff", "-r", "@", "--git", "--context", "0"], {
      cwd: wsRoot,
      timeoutMs: 4_000,
      signal,
    }),
  ])

  if (metaRes.code !== 0) return null
  const [changeId = "", emptyRaw = "true", ...descParts] = metaRes.stdout.trimEnd().split("\t")
  const empty = emptyRaw === "true"
  const description = descParts.join("\t").trim()
  const { changedLines, changedFiles } =
    diffRes.code === 0 ? countFilteredDiffStats(diffRes.stdout) : { changedLines: 0, changedFiles: 0 }

  // A main clone has .jj/repo as a directory (secondary workspaces have .jj/repo as a pointer file).
  let isMainClone = false
  try {
    isMainClone = statSync(path.join(wsRoot, ".jj", "repo")).isDirectory()
  } catch {}

  let strandedOnMain = false
  if (isMainClone && (!empty || description.length > 0)) {
    const offTrunk = await runCommand(
      "jj",
      [
        "--ignore-working-copy",
        "-R",
        wsRoot,
        "log",
        "-r",
        'trunk()..@ & (~empty() | description(glob:"?*"))',
        "--no-graph",
        "-T",
        "change_id.shortest(8)",
      ],
      { cwd: wsRoot, timeoutMs: 2_500, signal },
    )
    strandedOnMain = offTrunk.code === 0 && offTrunk.stdout.trim().length > 0
  }

  return {
    changeId,
    empty,
    description,
    changedLines,
    changedFiles,
    isMainClone,
    strandedOnMain,
  }
}

export async function readWgoStatus(
  directory: string,
  refresh = false,
  signal?: AbortSignal,
): Promise<WgoStatusResult> {
  const wsRoot = findJJRoot(directory) ?? (isWorkspaceGroupDir(directory) ? path.resolve(directory) : "")
  if (!wsRoot) {
    return {
      inWorkspace: false,
      directory,
      workspaceRoot: "",
      line: "",
      context: null,
      jj: null,
      agents: [],
    }
  }

  if (refresh) {
    await warmWgoCache(wsRoot, true)
  }

  const statuslineEnv = { OPENCODE: "", OPENCODE_SESSION_ID: "" }
  const [jsonRes, lineRes, agentsRes, jj] = await Promise.all([
    runCommand("wgo", ["statusline", "--json", "-C", wsRoot], { cwd: wsRoot, timeoutMs: 5_000, signal, env: statuslineEnv }),
    runCommand("wgo", ["statusline", "--no-color", "-C", wsRoot], { cwd: wsRoot, timeoutMs: 5_000, signal, env: statuslineEnv }),
    runCommand("wgo", ["agent", "status", "--json"], { cwd: wsRoot, timeoutMs: 4_000, signal }),
    inspectJJChange(wsRoot, signal),
  ])

  let context: WgoContext | null = null
  if (jsonRes.code === 0 && jsonRes.stdout.trim()) {
    try {
      context = JSON.parse(jsonRes.stdout) as WgoContext
    } catch {}
  }

  let agents: WgoAgentEntry[] = []
  if (agentsRes.code === 0 && agentsRes.stdout.trim()) {
    try {
      const all = JSON.parse(agentsRes.stdout) as WgoAgentEntry[]
      agents = all.filter(
        (a) =>
          a.workspace === wsRoot ||
          a.focus === wsRoot ||
          (a.conflicts && a.conflicts.length > 0 && a.workspace.startsWith(wsRoot)),
      )
    } catch {}
  }

  return {
    inWorkspace: true,
    directory,
    workspaceRoot: wsRoot,
    line: lineRes.code === 0 ? lineRes.stdout.trim() : "",
    context,
    jj,
    agents,
  }
}

function parseGitUnifiedDiff(raw: string, maxOutputBytes?: number): FileDiffInfo[] {
  const out: FileDiffInfo[] = []
  if (!raw.trim()) return out

  const sections = raw.split(/^(?=diff --git )/m)
  let usedBytes = 0
  const budget = maxOutputBytes && maxOutputBytes > 0 ? maxOutputBytes : Infinity

  for (const section of sections) {
    if (!section.startsWith("diff --git ")) continue
    const lines = section.split("\n")
    const header = lines[0] ?? ""
    const match = /^diff --git a\/(.+?) b\/(.+)$/.exec(header)
    let file = match?.[2] ?? ""
    if (!file) {
      const parts = header.split(" ")
      file = (parts[parts.length - 1] ?? "").replace(/^b\//, "")
    }
    if (!file) continue

    let status: "added" | "deleted" | "modified" = "modified"
    let additions = 0
    let deletions = 0
    let inHunk = false

    for (let i = 1; i < lines.length; i++) {
      const line = lines[i] ?? ""
      if (!inHunk) {
        if (line.startsWith("new file mode ")) status = "added"
        else if (line.startsWith("deleted file mode ")) status = "deleted"
        else if (line.startsWith("@@")) inHunk = true
        continue
      }
      if (line.startsWith("@@")) continue
      if (line.startsWith("+")) additions++
      else if (line.startsWith("-")) deletions++
    }

    const patchBytes = Buffer.byteLength(section, "utf8")
    const withinBudget = usedBytes + patchBytes <= budget
    const patch = withinBudget ? section : ""
    usedBytes += withinBudget ? patchBytes : 0

    out.push({
      file,
      patch,
      additions,
      deletions,
      status,
      ...(!withinBudget ? { more: true as const } : {}),
    })
  }

  return out
}

async function resolveTrunkBookmark(wsRoot: string, signal?: AbortSignal): Promise<string> {
  const res = await runCommand(
    "jj",
    [
      "--ignore-working-copy",
      "-R",
      wsRoot,
      "log",
      "-r",
      "trunk()",
      "--no-graph",
      "-T",
      'local_bookmarks.map(|b| b.name()).join("\\n")',
    ],
    { cwd: wsRoot, timeoutMs: 3_000, signal },
  )
  if (res.code === 0) {
    const first = res.stdout
      .split("\n")
      .map((s) => s.trim())
      .find(Boolean)
    if (first) return first
  }
  return "main"
}

async function resolveCurrentBookmarkOrChange(wsRoot: string, signal?: AbortSignal): Promise<string | undefined> {
  const bmRes = await runCommand(
    "jj",
    [
      "--ignore-working-copy",
      "-R",
      wsRoot,
      "log",
      "-r",
      "heads(::@ & bookmarks())",
      "--no-graph",
      "-T",
      'local_bookmarks.map(|b| b.name()).join("\\n") ++ "\\n"',
    ],
    { cwd: wsRoot, timeoutMs: 3_000, signal },
  )
  if (bmRes.code === 0) {
    const first = bmRes.stdout
      .split("\n")
      .map((s) => s.trim())
      .find(Boolean)
    if (first) return first
  }
  const chRes = await runCommand(
    "jj",
    ["--ignore-working-copy", "-R", wsRoot, "log", "-r", "@", "--no-graph", "-T", "change_id.shortest(8)"],
    { cwd: wsRoot, timeoutMs: 2_500, signal },
  )
  if (chRes.code === 0 && chRes.stdout.trim()) {
    return `@${chRes.stdout.trim()}`
  }
  return undefined
}

export function makeJJVcsProvider(): VcsDefinition {
  const rootFor = (scope: VcsScope): string | null =>
    findJJRoot(scope.directory) ?? findJJRoot(scope.worktree) ?? findJJRoot(scope.canonical)

  return {
    id: "jj",
    name: "Jujutsu",
    info: async (scope, { signal }): Promise<Vcs.Info> => {
      const wsRoot = rootFor(scope)
      if (!wsRoot) return { provider: "jj", branch: {} }
      const [current, def] = await Promise.all([
        resolveCurrentBookmarkOrChange(wsRoot, signal),
        resolveTrunkBookmark(wsRoot, signal),
      ])
      return {
        provider: "jj",
        branch: {
          ...(current ? { current } : {}),
          ...(def ? { default: def } : {}),
        },
      }
    },
    base: async (scope, { signal }): Promise<Vcs.Base | null> => {
      const wsRoot = rootFor(scope)
      if (!wsRoot) return null
      const trunk = await resolveTrunkBookmark(wsRoot, signal)
      return {
        name: trunk,
        ref: "trunk()",
        source: "default",
      }
    },
    branches: async (input: VcsBranchesInput, { signal }): Promise<Vcs.BranchList> => {
      const wsRoot = rootFor(input)
      if (!wsRoot) return []
      const res = await runCommand(
        "jj",
        ["--ignore-working-copy", "-R", wsRoot, "bookmark", "list", "-T", 'if(!remote, name ++ "\\n")'],
        { cwd: wsRoot, timeoutMs: 4_000, signal },
      )
      if (res.code !== 0) return []
      const query = input.search?.trim().toLowerCase() ?? ""
      const names = Array.from(
        new Set(
          res.stdout
            .split("\n")
            .map((s) => s.trim())
            .filter(Boolean)
            .filter((name) => !query || name.toLowerCase().includes(query)),
        ),
      )
      return input.limit && input.limit > 0 ? names.slice(0, input.limit) : names
    },
    status: async (scope, { signal }): Promise<readonly Vcs.FileStatus[]> => {
      const wsRoot = rootFor(scope)
      if (!wsRoot) return []
      const res = await runCommand(
        "jj",
        ["--ignore-working-copy", "-R", wsRoot, "diff", "-r", "@", "--git", "--context", "0"],
        { cwd: wsRoot, timeoutMs: 5_000, signal },
      )
      if (res.code !== 0) return []
      return parseGitUnifiedDiff(res.stdout).map(({ file, additions, deletions, status }) => ({
        file,
        additions,
        deletions,
        status,
      }))
    },
    diff: async (input: VcsDiffInput, { signal }): Promise<readonly FileDiffInfo[]> => {
      const wsRoot = rootFor(input)
      if (!wsRoot) return []
      const ctxLines = String(Math.max(0, input.context ?? 3))
      const baseRef = input.base?.trim() || "trunk()"
      const revArgs =
        input.mode === "working"
          ? ["-r", "@"]
          : input.mode === "committed"
            ? ["--from", baseRef, "--to", "@-"]
            : ["--from", baseRef, "--to", "@"]

      const res = await runCommand(
        "jj",
        ["--ignore-working-copy", "-R", wsRoot, "diff", ...revArgs, "--git", "--context", ctxLines],
        { cwd: wsRoot, timeoutMs: 8_000, signal },
      )
      if (res.code !== 0) return []
      return parseGitUnifiedDiff(res.stdout, input.maxOutputBytes)
    },
  }
}

function realOrResolved(p: string): string {
  try {
    return realpathSync(p)
  } catch {
    return path.resolve(p)
  }
}

export function resolveMainJJRepoRoot(wsRoot: string): string {
  const repoEntry = path.join(wsRoot, ".jj", "repo")
  try {
    const st = statSync(repoEntry)
    if (st.isDirectory()) return wsRoot
    if (st.isFile()) {
      const target = readFileSync(repoEntry, "utf8").trim()
      const resolvedRepoDir = path.resolve(path.join(wsRoot, ".jj"), target)
      // resolvedRepoDir is <mainClone>/.jj/repo -> parent of parent is <mainClone>
      return path.dirname(path.dirname(resolvedRepoDir))
    }
  } catch {}
  return wsRoot
}

export function configuredWorktreesRoot(homeDir = HOME): string {
  try {
    const cfgPath = path.join(homeDir, ".wgo", "config.toml")
    if (existsSync(cfgPath)) {
      const raw = readFileSync(cfgPath, "utf8")
      const match = /^\s*worktrees_dir\s*=\s*"([^"]+)"/m.exec(raw)
      if (match?.[1]) {
        return match[1].replace(/^~(?=$|\/)/, homeDir)
      }
    }
  } catch {}
  return path.join(homeDir, "Documents", "GitHub", "worktrees")
}

function sanitizeWorkspaceName(name: string): string {
  const cleaned = name
    .trim()
    .replace(/[^A-Za-z0-9._-]+/g, "-")
    .replace(/^-+|-+$/g, "")
  return cleaned || `ws-${Date.now().toString(36)}`
}

export function makeJJWorktreeStrategy(opts: { worktreesBase?: string } = {}): WorktreeDefinition {
  return {
    id: "wgo-jj",
    create: async ({ sourceDirectory, directory, branch }, { signal }) => {
      const jjRoot = findJJRoot(sourceDirectory)
      if (!jjRoot) {
        throw new Worktree.OperationError({ message: `${sourceDirectory} is not a jj repository` })
      }
      const mainRepo = resolveMainJJRepoRoot(jjRoot)
      const repoName = path.basename(mainRepo)
      const suggestedName = sanitizeWorkspaceName(path.basename(directory))
      const worktreesBase = opts.worktreesBase ?? configuredWorktreesRoot()

      let wsName = suggestedName
      let destDir = path.join(worktreesBase, wsName, repoName)
      let suffix = 2
      while (existsSync(destDir)) {
        wsName = `${suggestedName}-${suffix++}`
        destDir = path.join(worktreesBase, wsName, repoName)
      }

      await mkdir(path.dirname(destDir), { recursive: true })

      const revset = branch?.trim() || "trunk()"
      if (branch?.trim()) {
        const verify = await runCommand(
          "jj",
          ["--ignore-working-copy", "-R", mainRepo, "log", "-r", revset, "--no-graph", "-T", "commit_id.shortest(8)"],
          { cwd: mainRepo, timeoutMs: 4_000, signal },
        )
        if (verify.code !== 0) {
          throw new Worktree.OperationError({
            message: `Unknown starting jj revision or bookmark ${JSON.stringify(branch)}: ${verify.stderr.trim()}`,
          })
        }
      }

      const addRes = await runCommand(
        "jj",
        ["-R", mainRepo, "workspace", "add", "--name", wsName, "-r", revset, destDir],
        { cwd: mainRepo, timeoutMs: 15_000, signal },
      )
      if (addRes.code !== 0) {
        throw new Worktree.OperationError({
          message: `jj workspace add failed: ${addRes.stderr.trim() || addRes.stdout.trim()}`,
        })
      }

      // Create a matching bookmark on the new workspace's @ if none exists by that name yet,
      // so `wgo ls` and `wgo .` track the workspace immediately.
      if (!branch?.trim()) {
        await runCommand("jj", ["-R", destDir, "bookmark", "create", wsName, "-r", "@"], {
          cwd: destDir,
          timeoutMs: 4_000,
          signal,
        })
      }

      return { directory: destDir }
    },

    remove: async ({ directory, force }, { signal }) => {
      const wsRoot = findJJRoot(directory)
      if (!wsRoot || realOrResolved(wsRoot) !== realOrResolved(directory)) {
        throw new Worktree.OperationError({ message: `${directory} is not a jj workspace root` })
      }
      const mainRepo = resolveMainJJRepoRoot(wsRoot)
      if (realOrResolved(mainRepo) === realOrResolved(wsRoot)) {
        throw new Worktree.OperationError({ message: `Refusing to remove main jj clone ${mainRepo}` })
      }

      if (!force) {
        const check = await inspectJJChange(wsRoot, signal)
        if (check && (!check.empty || check.description.length > 0)) {
          throw new Worktree.OperationError({
            message: "jj workspace working copy (@) is non-empty or has a description; confirm force removal",
            forceRequired: true,
          })
        }
      }

      // Discover the jj workspace name registered for this directory.
      const listRes = await runCommand(
        "jj",
        ["--ignore-working-copy", "-R", mainRepo, "workspace", "list", "-T", 'name ++ "\\n"'],
        { cwd: mainRepo, timeoutMs: 5_000, signal },
      )

      let matchedName = ""
      if (listRes.code === 0) {
        const names = listRes.stdout
          .split("\n")
          .map((s) => s.trim())
          .filter(Boolean)
        for (const name of names) {
          const rootRes = await runCommand(
            "jj",
            ["--ignore-working-copy", "-R", mainRepo, "workspace", "root", "--name", name],
            { cwd: mainRepo, timeoutMs: 3_000, signal },
          )
          if (rootRes.code === 0 && realOrResolved(rootRes.stdout.trim()) === realOrResolved(wsRoot)) {
            matchedName = name
            break
          }
        }
      }

      if (matchedName) {
        const forgetRes = await runCommand("jj", ["-R", mainRepo, "workspace", "forget", matchedName], {
          cwd: mainRepo,
          timeoutMs: 8_000,
          signal,
        })
        if (forgetRes.code !== 0 && !force) {
          throw new Worktree.OperationError({
            message: `jj workspace forget ${matchedName} failed: ${forgetRes.stderr.trim()}`,
          })
        }
      }

      await rm(wsRoot, { recursive: true, force: true })
    },

    list: async (sourceDirectory, { signal }) => {
      const jjRoot = findJJRoot(sourceDirectory)
      if (!jjRoot) return []
      const mainRepo = resolveMainJJRepoRoot(jjRoot)
      const canonicalMain = realOrResolved(mainRepo)

      const listRes = await runCommand(
        "jj",
        ["--ignore-working-copy", "-R", mainRepo, "workspace", "list", "-T", 'name ++ "\\n"'],
        { cwd: mainRepo, timeoutMs: 5_000, signal },
      )
      if (listRes.code !== 0) {
        return existsSync(mainRepo) ? [{ directory: canonicalMain, type: "root" as const }] : []
      }

      const names = listRes.stdout
        .split("\n")
        .map((s) => s.trim())
        .filter(Boolean)

      const resolved = await Promise.all(
        names.map(async (name) => {
          const rootRes = await runCommand(
            "jj",
            ["--ignore-working-copy", "-R", mainRepo, "workspace", "root", "--name", name],
            { cwd: mainRepo, timeoutMs: 3_000, signal },
          )
          if (rootRes.code !== 0) return null
          const rawDir = rootRes.stdout.trim()
          if (!rawDir || !existsSync(rawDir)) return null
          const dir = realOrResolved(rawDir)
          return {
            directory: dir,
            type: dir === canonicalMain ? ("root" as const) : ("worktree" as const),
          }
        }),
      )

      const seen = new Set<string>()
      const entries: { directory: string; type: "root" | "worktree" }[] = []
      for (const item of resolved) {
        if (!item || seen.has(item.directory)) continue
        seen.add(item.directory)
        entries.push(item)
      }
      if (!seen.has(canonicalMain) && existsSync(mainRepo)) {
        entries.unshift({ directory: canonicalMain, type: "root" })
      }
      return entries
    },
  }
}
