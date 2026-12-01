# `wgo to` spends minutes searching before it checks anything out

## Summary

`wgo to https://github.com/opentdf/tests/pull/699` was slow because
`findExistingCheckout` shells out to `jj` once per discovered checkout of
the repo, and then again for every workspace of that repo. `opentdf/tests`
has dozens of workspaces, so the search is quadratic. The fetch and
workspace creation that follow are about 11 seconds.

A second bug keeps the search slow on every later run: the PR workspace
`wgo to` creates sits one directory below `discovery.scan_depth`, so
discovery never sees the checkout it just made.

## What was slow, and what was not

Observed on 2026-12-01 for `opentdf/tests` pull request 699
(`DSPX-5544-per-pr-cross-sdk-partial-decrypt-through-the-nfs-m`). The
clone already existed at `~/Documents/GitHub/mains/opentdf/tests`. The
operation log on that repo records the mutating half of the command:

| Time (local) | Operation | Duration |
| --- | --- | --- |
| 08:40:45–08:40:53 | `jj git fetch` (no `--branch`; every ref on origin) | 8s |
| 08:40:56 | `jj bookmark set` of the pin for PR 699, then PR 700 | <1s |
| 08:40:56 | `jj workspace add` and the new working-copy commit | <1s |

Nothing is recorded before 08:40:45. That gap is the search. `jj log` and
`jj git remote list` snapshot the workspace they run in, but an unchanged
snapshot is not stored, so a few thousand read-only invocations leave no
trace in the operation log.

Ruled out for this run:

- The pull request. It is one commit, two files, `+99/−11`, based on `main`.
- Stack resolution. The stack was PR 699 plus its one child, PR 700. Two
  pin operations, no second recorded fetch.
- Materializing the new workspace. `jj workspace add` lasted 95ms and the
  new tree is 226MB.
- The 217GB under `xtest/tmp/master` on the main checkout. That tree is
  gitignored (`/xtest/tmp/` in the repo `.gitignore`). A `jj log` in the
  main checkout, which snapshots before it reads, returned in 0.06s.

## The search

`runTo` looks for an existing checkout before it clones or fetches
(`findExistingCheckout` in `internal/cmd/to.go`). Discovery
(`internal/discovery/discovery.go`) walks `discovery.base_dirs` — here
`~/Documents/GitHub` — to depth `scan_depth` (4). A checkout is recorded
only when the walk `ReadDir`s the directory that contains `.jj`. At depth
4 the walk returns without reading.

Two layouts fall out of that:

| Layout | Example | Seen? |
| --- | --- | --- |
| Branch workspace, `<worktrees_dir>/<slug>/<repo>` | `worktrees/DSPX-4686/tests` | Yes. The repo directory is at depth 3. |
| PR workspace, `<worktrees_dir>/pr-<N>-<slug>/<owner>/<repo>` | `worktrees/pr-699-…/opentdf/tests` | No. The repo directory is at depth 4. |
| Main clone, `<mains_dir>/<owner>/<repo>` | `mains/opentdf/tests` | Yes. Depth 3. |

A count of `.jj` directories at that depth, skipping `node_modules`,
`.cache`, `vendor`, `dist`, and `rigs`, found about 205 checkouts. 46 of
them are workspaces of this same `opentdf/tests` clone. `jj workspace list`
on the clone reports 73 workspaces in total; the other 27 are PR workspaces
sitting below the depth limit.

For every discovered repo, `matchesRemote` runs `jj git remote list` inside
that checkout (`RemoteURLs` uses `runIn`, so jj snapshots it). For every
repo whose remote is `opentdf/tests` — all 46 — the lookup then:

1. Runs `jj log -r 'heads(::@ & bookmarks())'` in that checkout
   (`currentBookmark` → `NearestBookmark`).
2. Runs `jj workspace list`.
3. Runs the same `jj log` in **every** workspace on the list.

The bookmark did not exist yet, so none of the 46 passes returned early.
That is `46 × (1 + 73) ≈ 3400` log processes, plus one remote-list per
discovered repo and one workspace-list per matching checkout.

Measured in the main checkout immediately after:

| Command | Time |
| --- | --- |
| `jj git remote list` | 0.05s |
| `jj log -r 'heads(::@ & bookmarks())'` | 0.06s |
| `jj workspace list` | 0.04–0.11s |

At 0.06s each, the logs alone are about 200 seconds. The remote-lists add
about 10 seconds, the workspace-lists a few more. The original command was
not wall-clocked separately from this; the per-call cost and the operation
log are the evidence. Call it a few minutes, almost all of it before
`fetching latest...`.

`findOrCloneRepo` then walks discovery a second time and remote-lists
checkouts until it hits the clone. That is smaller than the quadratic pass,
but it is the same kind of work done twice.

The same shape is cheap for a repo with one checkout: one remote-list, one
log, one workspace-list. It is expensive only once a repo has many
workspaces, which is exactly the repo `wgo to` gets pointed at.

## Why the next run is slow too

The workspace created for PR 699 is

```
~/Documents/GitHub/worktrees/pr-699-DSPX-5544-per-pr-cross-sdk-partial-decrypt-through-the-nfs-m/opentdf/tests
```

Discovery cannot see it, so the next `wgo to` of that URL misses at
`findExistingCheckout` and repeats the quadratic search. It then fetches
every origin ref again (8 seconds this time) before `createWorktree` stats
the destination, notices the directory, and returns. Stack resolution does
not run on that path; the stat check happens first. The wasted work is the
search and the unfiltered fetch.

## Direction

The lookup needs one identification of the repo and one query for "which
workspace is on this bookmark", not one `jj` process per workspace per
discovered checkout.

- Collapse discovered checkouts that share a main repo before listing
  workspaces. The 46 entry points are one clone. A single pass over its 73
  workspaces is a few seconds; the current code does that pass 46 times.
- Stat the canonical destination (`pr-<N>-<slug>/<owner>/<repo>`, and the
  branch-workspace path) before scanning. That makes a repeat of this
  command a directory check, and it does not depend on raising
  `scan_depth` for every other command.
- The unfiltered `jj git fetch` in `runTo` is real but secondary. This run
  spent 8 seconds importing every origin ref, then pinned two commits the
  fetch had already brought down. Fetch the stack heads, not the whole
  remote, once the search is no longer the dominant term.
