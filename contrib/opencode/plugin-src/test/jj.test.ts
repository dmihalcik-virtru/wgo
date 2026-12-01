import { afterEach, describe, expect, test } from "bun:test"
import { existsSync, mkdirSync, mkdtempSync, realpathSync, rmSync, statSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import path from "node:path"
import {
  configuredWorktreesRoot,
  countFilteredDiffStats,
  findJJRoot,
  inspectJJChange,
  isWorkspaceGroupDir,
  makeJJVcsProvider,
  makeJJWorktreeStrategy,
  resolveMainJJRepoRoot,
  runCommand,
} from "../src/jj.ts"

const tempDirs: string[] = []

function makeTempDir(): string {
  const dir = mkdtempSync(path.join(tmpdir(), "wgo-opencode-jj-"))
  tempDirs.push(dir)
  return dir
}

afterEach(() => {
  while (tempDirs.length > 0) {
    const dir = tempDirs.pop()!
    rmSync(dir, { recursive: true, force: true })
  }
})

describe("jj VCS provider and wgo-jj worktree strategy", () => {
  test("countFilteredDiffStats ignores lockfiles and generated files", () => {
    const sample = [
      "diff --git a/src/app.ts b/src/app.ts",
      "@@ -1,0 +1,2 @@",
      "+const a = 1",
      "+const b = 2",
      "diff --git a/bun.lock b/bun.lock",
      "@@ -1,0 +1,500 @@",
      "+locked",
      "diff --git a/dist/gui-experimental.cjs b/dist/gui-experimental.cjs",
      "@@ -1,0 +1,300 @@",
      "+bundled",
    ].join("\n")

    expect(countFilteredDiffStats(sample)).toEqual({
      changedLines: 2,
      changedFiles: 1,
    })
  })

  test("configuredWorktreesRoot expands tilde from ~/.wgo/config.toml", () => {
    const fakeHome = makeTempDir()
    mkdirSync(path.join(fakeHome, ".wgo"), { recursive: true })
    writeFileSync(
      path.join(fakeHome, ".wgo", "config.toml"),
      '[worktree]\nworktrees_dir = "~/custom/worktrees"\n',
    )
    expect(configuredWorktreesRoot(fakeHome)).toBe(path.join(fakeHome, "custom", "worktrees"))
  })

  test("supports colocated main clone and non-colocated secondary jj workspace", async () => {
    const base = makeTempDir()
    const mainRepo = path.join(base, "mains", "demo")
    const worktreesBase = path.join(base, "worktrees")
    mkdirSync(mainRepo, { recursive: true })

    // Initialize colocated jj repo with main bookmark on initial commit.
    let res = await runCommand("jj", ["git", "init", "--colocate", mainRepo])
    expect(res.code).toBe(0)
    writeFileSync(path.join(mainRepo, "README.md"), "# demo\n")
    res = await runCommand("jj", ["-R", mainRepo, "describe", "-m", "init"], { cwd: mainRepo })
    expect(res.code).toBe(0)
    res = await runCommand("jj", ["-R", mainRepo, "bookmark", "create", "main", "-r", "@"], { cwd: mainRepo })
    expect(res.code).toBe(0)
    res = await runCommand("jj", ["-R", mainRepo, "new", "main"], { cwd: mainRepo })
    expect(res.code).toBe(0)

    const vcs = makeJJVcsProvider()
    const wt = makeJJWorktreeStrategy({ worktreesBase })
    const ac = new AbortController()
    const ctx = { signal: ac.signal }

    // Main clone clean on trunk.
    const mainCheck = await inspectJJChange(mainRepo)
    expect(mainCheck?.isMainClone).toBe(true)
    expect(mainCheck?.empty).toBe(true)
    expect(mainCheck?.strandedOnMain).toBe(false)

    // Create secondary non-colocated jj workspace via wgo-jj strategy.
    const created = await wt.create(
      {
        sourceDirectory: mainRepo,
        directory: path.join(worktreesBase, "feat-auth"),
      },
      ctx,
    )
    expect(created.directory).toBe(path.join(worktreesBase, "feat-auth", "demo"))
    expect(statSync(path.join(created.directory, ".jj", "repo")).isFile()).toBe(true)
    // Ensure non-colocated secondary workspaces without any .git entry work identically.
    rmSync(path.join(created.directory, ".git"), { recursive: true, force: true })
    expect(existsSync(path.join(created.directory, ".git"))).toBe(false)
    expect(findJJRoot(created.directory)).toBe(created.directory)
    expect(resolveMainJJRepoRoot(created.directory)).toBe(path.resolve(mainRepo))
    expect(isWorkspaceGroupDir(path.join(worktreesBase, "feat-auth"))).toBe(true)

    // Edit file in secondary workspace and snapshot via jj status.
    writeFileSync(path.join(created.directory, "feature.ts"), "export const ok = true\n")
    await runCommand("jj", ["-R", created.directory, "status"], { cwd: created.directory })

    const scope = {
      directory: created.directory,
      worktree: created.directory,
      canonical: mainRepo,
    }
    const info = await vcs.info(scope, ctx)
    expect(info.provider).toBe("jj")
    expect(info.branch.current).toBe("feat-auth")

    const baseInfo = await vcs.base(scope, ctx)
    expect(baseInfo?.ref).toBe("trunk()")

    const branches = await vcs.branches({ ...scope, search: "feat" }, ctx)
    expect(branches).toContain("feat-auth")

    const status = await vcs.status(scope, ctx)
    expect(status).toEqual([
      {
        file: "feature.ts",
        additions: 1,
        deletions: 0,
        status: "added",
      },
    ])

    const diffs = await vcs.diff({ ...scope, mode: "working" }, ctx)
    expect(diffs.length).toBe(1)
    expect(diffs[0]?.file).toBe("feature.ts")
    expect(diffs[0]?.patch).toContain("+export const ok = true")

    const listed = await wt.list(created.directory, ctx)
    expect(listed.some((e) => e.directory === realpathSync(mainRepo) && e.type === "root")).toBe(true)
    expect(listed.some((e) => e.directory === realpathSync(created.directory) && e.type === "worktree")).toBe(true)

    // Refuses to remove the main clone even with force.
    await expect(wt.remove({ directory: mainRepo, force: true }, ctx)).rejects.toThrow(/Refusing to remove main jj clone/)

    // Non-forced remove rejects dirty workspace; forced remove succeeds cleanly.
    await expect(wt.remove({ directory: created.directory, force: false }, ctx)).rejects.toThrow()
    await wt.remove({ directory: created.directory, force: true }, ctx)
    expect(existsSync(created.directory)).toBe(false)
  })
})
