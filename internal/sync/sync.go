// Package sync walks the per-repo jj DAG and aligns GitHub PR bases plus
// the wgo-stack marker block embedded in each PR body.
package sync

import (
	"errors"
	"fmt"
	"strings"

	"github.com/dmihalcik-virtru/wgo/internal/github"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
)

// DAGRevset selects the changes sync builds its graph from: every bookmarked
// change, plus the changes between them, up to the visible heads.
//
// It is a constant so TestDAGRevset_ParsesAgainstRealJJ can assert the real jj
// binary still accepts it. jj renamed the zero-argument `heads()` to
// `visible_heads()`, and because the revset only reaches jj as a string, the
// rename turned every `wgo sync` into "Failed to parse revset" with nothing in
// the build or the unit tests to catch it first.
const DAGRevset = "bookmarks() & ::visible_heads()"

// ErrGHStackUnavailable is returned when gh_stack="on" but native linking is
// not available (missing gh, gh-stack extension, gh < 2.90, or a non-colocated
// repo).
var ErrGHStackUnavailable = errors.New(
	"sync: gh_stack=on but `gh stack` is unavailable — install with `gh extension install github/gh-stack` " +
		"(needs gh >= 2.90 and a colocated repo), or set sync.gh_stack to \"auto\"/\"off\"")

// JJOps is the jj surface the sync algorithm needs. Mocked in tests.
type JJOps interface {
	GitFetch(repo, remote string, refs []string) error
	Log(repo, revset string) ([]jj.LogEntry, error)
	RemoteURLs(path string) (map[string]string, error)
	GitPush(repo string, opts jj.PushOpts) (jj.PushResult, error)
}

// GitHubOps is the github surface the sync algorithm needs. Mocked in tests.
type GitHubOps interface {
	GetPRStatus(repoPath, branch string) (*github.PRInfo, error)
	UpdatePRBase(repoPath string, prNumber int, baseBranch string) error
	GetPRBody(repoPath string, prNumber int) (string, error)
	UpdatePRBody(repoPath string, prNumber int, body string) error
	CreatePR(repoPath string, opts github.CreatePROpts) (github.PRInfo, error)
	AddLabels(repoPath string, prNumber int, labels []string) error
}

// Options controls a single Sync run.
type Options struct {
	// DefaultBase is the bookmark or remote ref new roots target when no
	// in-graph ancestor has an open PR. Typically the repo's default branch
	// (e.g. "main"). If empty, sync leaves the existing PR base alone.
	DefaultBase string
	// Fetch causes sync to run `jj git fetch` before reading the DAG. Set to
	// false in tests or when callers have already fetched.
	Fetch bool
	// DryRun reports what would change without calling GitHub mutators.
	DryRun bool
	// CreatePRs opens draft PRs for bookmarked changes that lack one, basing
	// each on the nearest ancestor with a PR (else DefaultBase).
	CreatePRs bool
	// Bookmarks restricts which bookmarks CreatePRs may open a PR for. Empty
	// means "every bookmark in the repo's DAG except wgo's own pin bookmarks"
	// — which, in a repo that also holds unrelated efforts' bookmarks, opens
	// PRs for all of them. Naming a pin bookmark here is an error, not a
	// silent skip; see reservedPins. Ancestor resolution still walks the whole
	// graph, so a scoped run bases its PR on an out-of-scope ancestor's PR
	// when that is the nearest one.
	Bookmarks []string
	// Labels are applied to every PR opened by CreatePRs. Existing PRs are
	// left alone.
	Labels []string
	// GHStackMode selects how stack topology is published: "auto" (default),
	// "on", or "off". See config.SyncConfig.GHStack.
	GHStackMode string
	// Linker publishes the stack to GitHub's native Stack. May be nil, which is
	// treated as "unavailable".
	Linker Linker
}

// Result describes the work sync performed (or would have performed in dry-run).
type Result struct {
	BaseChanges   []BaseChange
	MarkerUpdates []MarkerUpdate
	Skipped       []string       // bookmarks with no open PR
	PinsSkipped   []string       // wgo pin bookmarks --create-prs left alone
	Created       []PRCreation   // PRs opened by --create-prs
	Linked        []string       // branches linked into the native Stack (bottom→top)
	MarkerStrips  []MarkerUpdate // PRs whose wgo-stack marker was stripped (native migration)
}

// BaseChange records a PR base retarget.
type BaseChange struct {
	Bookmark string
	PR       int
	OldBase  string
	NewBase  string
}

// MarkerUpdate records a PR body marker refresh.
type MarkerUpdate struct {
	Bookmark string
	PR       int
}

// PRCreation records a PR opened during sync. PR is 0 in dry-run mode (nothing
// was actually created).
type PRCreation struct {
	Bookmark string
	PR       int
	Base     string
}

// Sync runs the per-repo PR base alignment + marker regeneration algorithm
// described in spec/gh-21.md against `repo`. It mutates GitHub state (unless
// DryRun is set) but never touches local jj state — jj auto-restacks
// descendants whenever an ancestor commit changes, so there is no rebase
// work for sync to do.
func Sync(jjc JJOps, ghc GitHubOps, repo string, opts Options) (*Result, error) {
	// Before the fetch: invalid flag input needs no network round trip to report.
	if err := CheckOptions(opts); err != nil {
		return nil, err
	}

	if opts.Fetch {
		if err := jjc.GitFetch(repo, "origin", nil); err != nil {
			return nil, fmt.Errorf("jj git fetch: %w", err)
		}
	}

	entries, err := jjc.Log(repo, DAGRevset)
	if err != nil {
		return nil, fmt.Errorf("jj log: %w", err)
	}
	graph, err := BuildFromLog(entries)
	if err != nil {
		return nil, err
	}

	prs := make(map[string]*github.PRInfo, len(graph.Nodes))
	for bm := range graph.Nodes {
		pr, err := ghc.GetPRStatus(repo, bm)
		if err != nil {
			continue
		}
		if pr != nil {
			prs[bm] = pr
		}
	}

	result := &Result{}
	hasPR := func(name string) bool { _, ok := prs[name]; return ok }

	order, err := graph.TopoSort()
	if err != nil {
		return nil, err
	}

	// Create PRs for bookmarked changes that lack one, bottom→top so each new
	// PR's ancestor already has a PR to base on.
	if opts.CreatePRs {
		inScope := scopeFilter(opts.Bookmarks)
		for _, bm := range order {
			if _, ok := prs[bm]; ok {
				continue
			}
			if !inScope(bm) {
				// Say so: a pin shows up in no other output, and a user's own
				// `pr-<N>-x` branch would otherwise vanish without a word.
				if github.IsPinBookmark(bm) {
					result.PinsSkipped = append(result.PinsSkipped, bm)
				}
				continue
			}
			// The trunk bookmark is in the DAG like any other, but it is the
			// thing stacks are opened *against*, never a PR head.
			if bm == opts.DefaultBase {
				continue
			}
			base := graph.NearestAncestorWith(bm, hasPR)
			if base == "" {
				base = opts.DefaultBase
			}
			if base == "" || base == bm {
				continue // no base to open against, or it would target itself
			}
			if opts.DryRun {
				result.Created = append(result.Created, PRCreation{Bookmark: bm, Base: base})
				continue
			}
			// Publish the bookmark so GitHub sees a real head ref before opening.
			if _, err := jjc.GitPush(repo, jj.PushOpts{Bookmarks: []string{bm}, AllowNew: true}); err != nil &&
				!errors.Is(err, jj.ErrNothingToPush) {
				return result, fmt.Errorf("push bookmark %s: %w", bm, err)
			}
			title, body := prTitleBody(graph.Nodes[bm])
			pr, err := ghc.CreatePR(repo, github.CreatePROpts{
				Title: title, Body: body, Head: bm, Base: base, Draft: true,
			})
			if err != nil {
				return result, fmt.Errorf("create PR for %s: %w", bm, err)
			}
			created := pr
			prs[bm] = &created
			result.Created = append(result.Created, PRCreation{Bookmark: bm, PR: pr.Number, Base: base})
			if len(opts.Labels) > 0 {
				if err := ghc.AddLabels(repo, pr.Number, opts.Labels); err != nil {
					// The PR exists; only labelling failed. Say so explicitly
					// rather than letting the caller think nothing was created.
					return result, fmt.Errorf("label PR #%d (%s): %w", pr.Number, bm, err)
				}
			}
		}
	}

	for _, bm := range order {
		pr := prs[bm]
		if pr == nil {
			result.Skipped = append(result.Skipped, bm)
			continue
		}

		desired := graph.NearestAncestorWith(bm, hasPR)
		if desired == "" {
			desired = opts.DefaultBase
		}
		if desired != "" && pr.BaseRefName != desired {
			result.BaseChanges = append(result.BaseChanges, BaseChange{
				Bookmark: bm, PR: pr.Number, OldBase: pr.BaseRefName, NewBase: desired,
			})
			if !opts.DryRun {
				if err := ghc.UpdatePRBase(repo, pr.Number, desired); err != nil {
					return result, fmt.Errorf("update PR #%d base: %w", pr.Number, err)
				}
			}
		}
	}

	// Decide how to publish topology: native GitHub Stack vs the wgo-stack
	// marker block.
	native, err := useNativeStack(opts, repo)
	if err != nil {
		return result, err
	}
	if native {
		if err := publishNativeStack(ghc, repo, order, prs, opts, result); err != nil {
			return result, err
		}
		return result, nil
	}

	for _, bm := range order {
		pr := prs[bm]
		if pr == nil {
			continue
		}
		newBody, changed, err := refreshMarker(ghc, repo, pr, bm, graph, prs)
		if err != nil {
			return result, fmt.Errorf("refresh marker for #%d: %w", pr.Number, err)
		}
		if !changed {
			continue
		}
		result.MarkerUpdates = append(result.MarkerUpdates, MarkerUpdate{Bookmark: bm, PR: pr.Number})
		if !opts.DryRun {
			if err := ghc.UpdatePRBody(repo, pr.Number, newBody); err != nil {
				return result, fmt.Errorf("update PR #%d body: %w", pr.Number, err)
			}
		}
	}

	return result, nil
}

// scopeFilter returns a predicate reporting whether a bookmark is in scope.
// An empty list means "everything", preserving the unscoped behaviour.
//
// "Everything" excludes wgo's reserved pin bookmarks. `wgo to <PR-URL>` creates
// a local `pr-<N>-<slug>` bookmark to pin a PR head it could not track, so a
// repo visited that way carries bookmarks for other people's PRs — bookmarks
// that already have a PR and usually are not ours to push. See reservedPins for
// what publishing one costs.
func scopeFilter(bookmarks []string) func(string) bool {
	if len(bookmarks) == 0 {
		return func(bm string) bool { return !github.IsPinBookmark(bm) }
	}
	set := make(map[string]struct{}, len(bookmarks))
	for _, b := range bookmarks {
		set[b] = struct{}{}
	}
	// An explicitly named pin is rejected by reservedPins before sync does any
	// work, so the exclusion here is only reached on the unscoped path.
	return func(bm string) bool {
		_, ok := set[bm]
		return ok && !github.IsPinBookmark(bm)
	}
}

// CheckOptions rejects option combinations Sync would refuse, so a caller that
// syncs several repos can report them once instead of once per repo.
func CheckOptions(opts Options) error {
	if !opts.CreatePRs {
		return nil
	}
	reserved := reservedPins(opts.Bookmarks)
	if len(reserved) == 0 {
		return nil
	}
	return fmt.Errorf("sync: refusing to open a PR for %s: the pr-<N>- prefix is reserved for the "+
		"local bookmarks `wgo to <PR-URL>` creates to pin an existing PR's head. Name the bookmark "+
		"holding your own work (if this is your own branch, rename it), or drop --bookmark to sync "+
		"every other bookmark",
		strings.Join(reserved, ", "))
}

// reservedPins returns the entries of bookmarks that name one of wgo's pin
// bookmarks. Naming one is rejected rather than quietly skipped: the unscoped
// run never meant to include them, but someone who typed the name asked for
// something specific and deserves to hear that it will not happen.
//
// Opening a PR for a pin publishes a second head ref for a PR that already
// exists. It also breaks the thing the pin was for: once the bookmark has a
// tracked remote counterpart, `wgo to <PR-URL>` will not move it any more, and
// every later visit to that PR fails on a bookmark wgo created itself.
func reservedPins(bookmarks []string) []string {
	var reserved []string
	for _, b := range bookmarks {
		if github.IsPinBookmark(b) {
			reserved = append(reserved, b)
		}
	}
	return reserved
}

// prTitleBody derives a PR title and body from the bookmarked change's
// description: first line as the title, the remainder as the body. Falls back
// to the bookmark name when the change has no description, which is what a
// fresh `jj new` looks like.
func prTitleBody(n *Node) (title, body string) {
	if n == nil {
		return "", ""
	}
	desc := strings.TrimSpace(n.Description)
	if desc == "" {
		return n.Bookmark, ""
	}
	title, rest, _ := strings.Cut(desc, "\n")
	return strings.TrimSpace(title), strings.TrimSpace(rest)
}

// useNativeStack resolves the effective gh_stack mode against linker
// availability. "off" never uses native linking; "on" requires it (erroring
// otherwise); "auto" uses it when available.
func useNativeStack(opts Options, repo string) (bool, error) {
	mode := opts.GHStackMode
	if mode == "" {
		mode = "auto"
	}
	available := opts.Linker != nil && opts.Linker.Available(repo)
	switch mode {
	case "off":
		return false, nil
	case "on":
		if !available {
			return false, ErrGHStackUnavailable
		}
		return true, nil
	case "auto":
		return available, nil
	default:
		return false, fmt.Errorf("sync: invalid gh_stack mode %q", mode)
	}
}

// publishNativeStack links the stack's PR branches into GitHub's native Stack
// (when there are >= 2 PRs) and strips any lingering wgo-stack marker from
// affected PR bodies — in the native path, wgo no longer writes marker blocks.
func publishNativeStack(ghc GitHubOps, repo string, order []string, prs map[string]*github.PRInfo, opts Options, result *Result) error {
	var linked []string
	for _, bm := range order {
		if _, ok := prs[bm]; ok {
			linked = append(linked, bm)
		}
	}
	if len(linked) >= 2 {
		if !opts.DryRun {
			if err := opts.Linker.Link(repo, linked); err != nil {
				return fmt.Errorf("gh stack link: %w", err)
			}
		}
		result.Linked = linked
	}

	for _, bm := range order {
		pr := prs[bm]
		if pr == nil {
			continue
		}
		body, err := ghc.GetPRBody(repo, pr.Number)
		if err != nil {
			return fmt.Errorf("get PR #%d body: %w", pr.Number, err)
		}
		stripped := StripMarker(body)
		if strings.TrimSpace(stripped) == strings.TrimSpace(body) {
			continue // no marker to remove
		}
		result.MarkerStrips = append(result.MarkerStrips, MarkerUpdate{Bookmark: bm, PR: pr.Number})
		if !opts.DryRun {
			if err := ghc.UpdatePRBody(repo, pr.Number, stripped); err != nil {
				return fmt.Errorf("update PR #%d body: %w", pr.Number, err)
			}
		}
	}
	return nil
}

// refreshMarker computes the new PR body for `bookmark` with an up-to-date
// stack marker. Returns (newBody, changed, err); changed is false when the
// PR body already matches the rendered marker.
func refreshMarker(ghc GitHubOps, repo string, pr *github.PRInfo, bookmark string, g *Graph, prs map[string]*github.PRInfo) (string, bool, error) {
	body, err := ghc.GetPRBody(repo, pr.Number)
	if err != nil {
		return "", false, err
	}

	stackID := ExtractStackID(body)
	if stackID == "" {
		stackID = bookmark
	}

	nodes := make([]MarkerNode, 0, len(g.Nodes))
	branchByKey := map[string]string{}
	prByKey := map[string]int{}
	for _, n := range g.Nodes {
		key := n.Bookmark // single-repo: key == bookmark name
		nodes = append(nodes, MarkerNode{
			Key: key, Branch: n.Bookmark, Parents: n.Parents,
			PRNumber: prNumberOf(prs[n.Bookmark]),
		})
		branchByKey[key] = n.Bookmark
		if p, ok := prs[n.Bookmark]; ok {
			prByKey[key] = p.Number
		}
	}

	marker := Marker{StackID: stackID, Self: bookmark, Nodes: nodes}
	rendered := marker.Render()
	updated := ApplyMarker(body, rendered)
	return updated, !strings.EqualFold(strings.TrimSpace(updated), strings.TrimSpace(body)), nil
}

func prNumberOf(pr *github.PRInfo) int {
	if pr == nil {
		return 0
	}
	return pr.Number
}
