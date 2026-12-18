package sync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dmihalcik-virtru/wgo/internal/github"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
)

// --- fakes ---

type fakeJJ struct {
	entries []jj.LogEntry
	pushed  [][]string
	fetched int
}

func (f *fakeJJ) GitFetch(string, string, []string) error      { f.fetched++; return nil }
func (f *fakeJJ) Log(string, string) ([]jj.LogEntry, error)    { return f.entries, nil }
func (f *fakeJJ) RemoteURLs(string) (map[string]string, error) { return nil, nil }
func (f *fakeJJ) GitPush(_ string, opts jj.PushOpts) (jj.PushResult, error) {
	f.pushed = append(f.pushed, opts.Bookmarks)
	return jj.PushResult{}, nil
}

type fakeGH struct {
	prs         map[string]*github.PRInfo // by head branch (open)
	bodies      map[int]string
	created     []github.CreatePROpts
	baseUpdates map[int]string
	bodyUpdates map[int]string
	labels      map[int][]string
	nextNum     int
}

func newFakeGH() *fakeGH {
	return &fakeGH{
		prs:         map[string]*github.PRInfo{},
		bodies:      map[int]string{},
		baseUpdates: map[int]string{},
		bodyUpdates: map[int]string{},
		labels:      map[int][]string{},
		nextNum:     100,
	}
}

func (g *fakeGH) GetPRStatus(_, branch string) (*github.PRInfo, error) {
	return g.prs[branch], nil
}
func (g *fakeGH) UpdatePRBase(_ string, n int, base string) error {
	g.baseUpdates[n] = base
	return nil
}
func (g *fakeGH) GetPRBody(_ string, n int) (string, error) { return g.bodies[n], nil }
func (g *fakeGH) UpdatePRBody(_ string, n int, body string) error {
	g.bodyUpdates[n] = body
	g.bodies[n] = body
	return nil
}
func (g *fakeGH) CreatePR(_ string, opts github.CreatePROpts) (github.PRInfo, error) {
	g.created = append(g.created, opts)
	g.nextNum++
	pr := github.PRInfo{Number: g.nextNum, State: "open", Branch: opts.Head, BaseRefName: opts.Base, IsDraft: opts.Draft}
	g.prs[opts.Head] = &pr
	return pr, nil
}
func (g *fakeGH) AddLabels(_ string, n int, labels []string) error {
	g.labels[n] = append(g.labels[n], labels...)
	return nil
}

type fakeLinker struct {
	available bool
	linked    [][]string
}

func (l *fakeLinker) Available(string) bool { return l.available }
func (l *fakeLinker) Link(_ string, branches []string) error {
	l.linked = append(l.linked, branches)
	return nil
}

// linearEntries returns jj log entries for trunk ← a ← b ← c (a/b/c bookmarked).
func linearEntries() []jj.LogEntry {
	return []jj.LogEntry{
		{ChangeID: "ca", Bookmarks: []string{"a"}, Parents: []string{"trunk"}},
		{ChangeID: "cb", Bookmarks: []string{"b"}, Parents: []string{"ca"}},
		{ChangeID: "cc", Bookmarks: []string{"c"}, Parents: []string{"cb"}},
	}
}

func openPR(num int, head, base string) *github.PRInfo {
	return &github.PRInfo{Number: num, State: "open", Branch: head, BaseRefName: base}
}

// --- tests ---

func TestSync_CreatePRs_BaseSelection(t *testing.T) {
	jjc := &fakeJJ{entries: linearEntries()}
	ghc := newFakeGH() // no existing PRs
	opts := Options{DefaultBase: "main", CreatePRs: true, GHStackMode: "off"}

	res, err := Sync(jjc, ghc, "/repo", opts)
	require.NoError(t, err)
	require.Len(t, ghc.created, 3)

	// Created bottom→top with the right bases.
	byHead := map[string]github.CreatePROpts{}
	for _, c := range ghc.created {
		byHead[c.Head] = c
		assert.True(t, c.Draft, "PRs are opened as drafts")
	}
	assert.Equal(t, "main", byHead["a"].Base)
	assert.Equal(t, "a", byHead["b"].Base)
	assert.Equal(t, "b", byHead["c"].Base)

	// Each new bookmark was pushed before opening its PR.
	var pushedAll []string
	for _, p := range jjc.pushed {
		pushedAll = append(pushedAll, p...)
	}
	assert.ElementsMatch(t, []string{"a", "b", "c"}, pushedAll)
	assert.Len(t, res.Created, 3)
}

// trunkEntries returns main ← a ← b, with the trunk bookmark itself in the
// DAG — which is what `bookmarks() & ::visible_heads()` actually returns in a
// real repo.
func trunkEntries() []jj.LogEntry {
	return []jj.LogEntry{
		{ChangeID: "cm", Bookmarks: []string{"main"}},
		{ChangeID: "ca", Bookmarks: []string{"a"}, Parents: []string{"cm"}},
		{ChangeID: "cb", Bookmarks: []string{"b"}, Parents: []string{"ca"}},
	}
}

func createdHeads(ghc *fakeGH) []string {
	heads := make([]string, 0, len(ghc.created))
	for _, c := range ghc.created {
		heads = append(heads, c.Head)
	}
	return heads
}

func TestSync_CreatePRs_SkipsTrunkBookmark(t *testing.T) {
	jjc := &fakeJJ{entries: trunkEntries()}
	ghc := newFakeGH()
	opts := Options{DefaultBase: "main", CreatePRs: true, GHStackMode: "off"}

	res, err := Sync(jjc, ghc, "/repo", opts)
	require.NoError(t, err)

	assert.ElementsMatch(t, []string{"a", "b"}, createdHeads(ghc),
		"the trunk bookmark is never a PR head")
	assert.NotContains(t, jjc.pushed, []string{"main"}, "trunk is not pushed as a new head")
	for _, c := range res.Created {
		assert.NotEqual(t, c.Bookmark, c.Base, "no PR targets itself")
	}
}

func TestSync_CreatePRs_ScopedToBookmarks(t *testing.T) {
	jjc := &fakeJJ{entries: trunkEntries()}
	ghc := newFakeGH()
	opts := Options{DefaultBase: "main", CreatePRs: true, GHStackMode: "off",
		Bookmarks: []string{"b"}}

	_, err := Sync(jjc, ghc, "/repo", opts)
	require.NoError(t, err)

	require.Len(t, ghc.created, 1, "only the scoped bookmark gets a PR")
	assert.Equal(t, "b", ghc.created[0].Head)
	// `a` is in-graph but out of scope, so it has no PR to base on; sync falls
	// through to the default base rather than inventing one.
	assert.Equal(t, "main", ghc.created[0].Base)
}

func TestSync_CreatePRs_TitleAndBodyFromDescription(t *testing.T) {
	jjc := &fakeJJ{entries: []jj.LogEntry{
		{ChangeID: "cm", Bookmarks: []string{"main"}},
		{ChangeID: "ca", Bookmarks: []string{"a"}, Parents: []string{"cm"},
			Description: "✨ feat(sync): scope PR creation\n\nDetail line.\n"},
		{ChangeID: "cb", Bookmarks: []string{"b"}, Parents: []string{"ca"}},
	}}
	ghc := newFakeGH()
	opts := Options{DefaultBase: "main", CreatePRs: true, GHStackMode: "off"}

	_, err := Sync(jjc, ghc, "/repo", opts)
	require.NoError(t, err)

	byHead := map[string]github.CreatePROpts{}
	for _, c := range ghc.created {
		byHead[c.Head] = c
	}
	assert.Equal(t, "✨ feat(sync): scope PR creation", byHead["a"].Title)
	assert.Equal(t, "Detail line.", byHead["a"].Body)
	// A description-less change (a fresh `jj new`) falls back to the bookmark.
	assert.Equal(t, "b", byHead["b"].Title)
	assert.Empty(t, byHead["b"].Body)
}

func TestSync_CreatePRs_AppliesLabels(t *testing.T) {
	jjc := &fakeJJ{entries: trunkEntries()}
	ghc := newFakeGH()
	opts := Options{DefaultBase: "main", CreatePRs: true, GHStackMode: "off",
		Labels: []string{"root-integrity"}}

	res, err := Sync(jjc, ghc, "/repo", opts)
	require.NoError(t, err)
	require.Len(t, res.Created, 2)
	for _, c := range res.Created {
		assert.Equal(t, []string{"root-integrity"}, ghc.labels[c.PR])
	}
}

func TestSync_CreatePRs_NoLabelsMeansNoLabelCall(t *testing.T) {
	jjc := &fakeJJ{entries: trunkEntries()}
	ghc := newFakeGH()

	_, err := Sync(jjc, ghc, "/repo", Options{DefaultBase: "main", CreatePRs: true, GHStackMode: "off"})
	require.NoError(t, err)
	assert.Empty(t, ghc.labels)
}

func TestSync_CreatePRs_DryRunCreatesNothing(t *testing.T) {
	jjc := &fakeJJ{entries: linearEntries()}
	ghc := newFakeGH()
	opts := Options{DefaultBase: "main", CreatePRs: true, GHStackMode: "off", DryRun: true}

	res, err := Sync(jjc, ghc, "/repo", opts)
	require.NoError(t, err)
	assert.Empty(t, ghc.created, "dry-run creates no PRs")
	assert.Empty(t, jjc.pushed, "dry-run pushes nothing")
	assert.Len(t, res.Created, 3, "dry-run still reports what would be created")
}

func TestSync_MarkerPath_WhenGHStackOff(t *testing.T) {
	jjc := &fakeJJ{entries: linearEntries()}
	ghc := newFakeGH()
	ghc.prs = map[string]*github.PRInfo{
		"a": openPR(1, "a", "main"), "b": openPR(2, "b", "a"), "c": openPR(3, "c", "b"),
	}
	link := &fakeLinker{available: true} // available, but mode off
	opts := Options{DefaultBase: "main", GHStackMode: "off", Linker: link}

	res, err := Sync(jjc, ghc, "/repo", opts)
	require.NoError(t, err)
	assert.Empty(t, link.linked, "off mode never links")
	assert.NotEmpty(t, res.MarkerUpdates, "off mode writes markers")
}

func TestSync_NativePath_LinksAndSkipsMarkers(t *testing.T) {
	jjc := &fakeJJ{entries: linearEntries()}
	ghc := newFakeGH()
	ghc.prs = map[string]*github.PRInfo{
		"a": openPR(1, "a", "main"), "b": openPR(2, "b", "a"), "c": openPR(3, "c", "b"),
	}
	link := &fakeLinker{available: true}
	opts := Options{DefaultBase: "main", GHStackMode: "auto", Linker: link}

	res, err := Sync(jjc, ghc, "/repo", opts)
	require.NoError(t, err)
	require.Len(t, link.linked, 1)
	assert.Equal(t, []string{"a", "b", "c"}, link.linked[0], "linked bottom→top")
	assert.Empty(t, res.MarkerUpdates, "native path writes no markers")
	assert.Equal(t, []string{"a", "b", "c"}, res.Linked)
}

func TestSync_NativePath_StripsExistingMarker(t *testing.T) {
	jjc := &fakeJJ{entries: linearEntries()}
	ghc := newFakeGH()
	ghc.prs = map[string]*github.PRInfo{
		"a": openPR(1, "a", "main"), "b": openPR(2, "b", "a"), "c": openPR(3, "c", "b"),
	}
	// PR #2 has a pre-existing marker block that should be stripped on migration.
	marked := Marker{StackID: "b", Self: "b", Nodes: []MarkerNode{{Key: "b", Branch: "b"}}}.Render()
	ghc.bodies[2] = "Intro text.\n\n" + marked + "\n\nOutro."
	link := &fakeLinker{available: true}
	opts := Options{DefaultBase: "main", GHStackMode: "auto", Linker: link}

	res, err := Sync(jjc, ghc, "/repo", opts)
	require.NoError(t, err)
	require.Len(t, res.MarkerStrips, 1)
	assert.Equal(t, 2, res.MarkerStrips[0].PR)
	assert.NotContains(t, ghc.bodyUpdates[2], "wgo-stack", "marker removed from PR #2 body")
	assert.Contains(t, ghc.bodyUpdates[2], "Intro text.", "user text preserved")
	assert.Contains(t, ghc.bodyUpdates[2], "Outro.")
}

func TestSync_OnMode_ErrorsWhenUnavailable(t *testing.T) {
	jjc := &fakeJJ{entries: linearEntries()}
	ghc := newFakeGH()
	ghc.prs = map[string]*github.PRInfo{"a": openPR(1, "a", "main"), "b": openPR(2, "b", "a")}
	opts := Options{DefaultBase: "main", GHStackMode: "on", Linker: &fakeLinker{available: false}}

	_, err := Sync(jjc, ghc, "/repo", opts)
	require.ErrorIs(t, err, ErrGHStackUnavailable)
}

func TestSync_AutoFallsBackToMarkerWhenUnavailable(t *testing.T) {
	jjc := &fakeJJ{entries: linearEntries()}
	ghc := newFakeGH()
	ghc.prs = map[string]*github.PRInfo{"a": openPR(1, "a", "main"), "b": openPR(2, "b", "a")}
	link := &fakeLinker{available: false}
	opts := Options{DefaultBase: "main", GHStackMode: "auto", Linker: link}

	res, err := Sync(jjc, ghc, "/repo", opts)
	require.NoError(t, err)
	assert.Empty(t, link.linked)
	assert.NotEmpty(t, res.MarkerUpdates, "auto falls back to marker path when unavailable")
}

func TestSync_SinglePRSkipsLinking(t *testing.T) {
	jjc := &fakeJJ{entries: []jj.LogEntry{{ChangeID: "ca", Bookmarks: []string{"a"}, Parents: []string{"trunk"}}}}
	ghc := newFakeGH()
	ghc.prs = map[string]*github.PRInfo{"a": openPR(1, "a", "main")}
	link := &fakeLinker{available: true}
	opts := Options{DefaultBase: "main", GHStackMode: "auto", Linker: link}

	res, err := Sync(jjc, ghc, "/repo", opts)
	require.NoError(t, err)
	assert.Empty(t, link.linked, "a single-PR stack has no topology to link")
	assert.Empty(t, res.Linked)
	assert.Empty(t, res.MarkerUpdates, "native mode writes no markers even for a single PR")
}

func TestSync_InvalidMode(t *testing.T) {
	jjc := &fakeJJ{entries: linearEntries()}
	ghc := newFakeGH()
	_, err := Sync(jjc, ghc, "/repo", Options{GHStackMode: "bogus"})
	require.Error(t, err)
}

// A repo visited with `wgo to <PR-URL>` carries local `pr-<N>-<slug>`
// bookmarks pinning PR heads wgo could not track. They are wgo's, not the
// user's work, and pushing one publishes a duplicate head ref for a PR that
// already exists — after which `wgo to` on that URL refuses to move the pin
// ever again.
func TestSync_CreatePRs_SkipsPinBookmarks(t *testing.T) {
	jjc := &fakeJJ{entries: []jj.LogEntry{
		{ChangeID: "ca", Bookmarks: []string{"a"}, Parents: []string{"trunk"}},
		{ChangeID: "cp", Bookmarks: []string{"pr-7-their-feature"}, Parents: []string{"trunk"}},
	}}
	ghc := newFakeGH()
	opts := Options{DefaultBase: "main", CreatePRs: true, GHStackMode: "off"}

	res, err := Sync(jjc, ghc, "/repo", opts)
	require.NoError(t, err)

	require.Len(t, ghc.created, 1, "only the user's own bookmark gets a PR")
	assert.Equal(t, "a", ghc.created[0].Head)
	assert.Equal(t, []PRCreation{{Bookmark: "a", PR: 101, Base: "main"}}, res.Created)

	var pushed []string
	for _, p := range jjc.pushed {
		pushed = append(pushed, p...)
	}
	assert.NotContains(t, pushed, "pr-7-their-feature", "the pin must never reach the remote")
}

// Dry-run is the mode people reach for to find out what an unscoped
// --create-prs would do, so it has to report the same exclusion; a pin listed
// there would send them looking for a --bookmark scope they do not need.
func TestSync_CreatePRs_DryRunSkipsPinBookmarks(t *testing.T) {
	jjc := &fakeJJ{entries: []jj.LogEntry{
		{ChangeID: "ca", Bookmarks: []string{"a"}, Parents: []string{"trunk"}},
		{ChangeID: "cp", Bookmarks: []string{"pr-7-their-feature"}, Parents: []string{"trunk"}},
	}}
	ghc := newFakeGH()

	res, err := Sync(jjc, ghc, "/repo", Options{DefaultBase: "main", CreatePRs: true, DryRun: true, GHStackMode: "off"})
	require.NoError(t, err)
	assert.Equal(t, []PRCreation{{Bookmark: "a", Base: "main"}}, res.Created)
}

// An unscoped run never meant to include pins, so skipping them silently is
// right. Typing one is a different act: it asks for something specific, and
// quietly doing nothing would read as "done".
func TestSync_CreatePRs_RejectsExplicitPinBookmark(t *testing.T) {
	jjc := &fakeJJ{entries: []jj.LogEntry{
		{ChangeID: "cp", Bookmarks: []string{"pr-7-their-feature"}, Parents: []string{"trunk"}},
	}}
	ghc := newFakeGH()
	opts := Options{
		DefaultBase: "main", CreatePRs: true, GHStackMode: "off",
		Bookmarks: []string{"pr-7-their-feature"},
	}

	_, err := Sync(jjc, ghc, "/repo", opts)

	require.Error(t, err)
	assert.ErrorContains(t, err, "pr-7-their-feature")
	assert.Empty(t, jjc.pushed)
	assert.Empty(t, ghc.created)
}

// The rejection is about --create-prs' scope. Base alignment and marker
// refresh for bookmarks that already have PRs must stay reachable.
func TestSync_PinBookmarkScopeIsFineWithoutCreatePRs(t *testing.T) {
	jjc := &fakeJJ{entries: linearEntries()}
	ghc := newFakeGH()
	ghc.prs = map[string]*github.PRInfo{"b": openPR(2, "b", "wrong-base")}
	opts := Options{DefaultBase: "main", GHStackMode: "off", Bookmarks: []string{"pr-7-their-feature"}}

	res, err := Sync(jjc, ghc, "/repo", opts)
	require.NoError(t, err)
	assert.Equal(t, "main", ghc.baseUpdates[2])
	assert.NotEmpty(t, res.BaseChanges)
}

// A branch that merely starts with "pr-" belongs to whoever made it.
func TestSync_CreatePRs_PrefixLookalikeIsNotReserved(t *testing.T) {
	jjc := &fakeJJ{entries: []jj.LogEntry{
		{ChangeID: "cr", Bookmarks: []string{"pr-review-fixes"}, Parents: []string{"trunk"}},
	}}
	ghc := newFakeGH()

	res, err := Sync(jjc, ghc, "/repo", Options{DefaultBase: "main", CreatePRs: true, GHStackMode: "off"})
	require.NoError(t, err)
	require.Len(t, ghc.created, 1)
	assert.Equal(t, "pr-review-fixes", ghc.created[0].Head)
	assert.NotEmpty(t, res.Created)
}

// One pin among legitimate names must fail the whole run: filtering it out and
// proceeding would open a PR for "a" the user may not have meant to publish yet.
func TestSync_CreatePRs_RejectsMixedBookmarkList(t *testing.T) {
	jjc := &fakeJJ{entries: []jj.LogEntry{
		{ChangeID: "ca", Bookmarks: []string{"a"}, Parents: []string{"trunk"}},
	}}
	ghc := newFakeGH()
	opts := Options{
		DefaultBase: "main", CreatePRs: true, GHStackMode: "off",
		Bookmarks: []string{"a", "pr-7-x", "pr-8-y"},
	}

	_, err := Sync(jjc, ghc, "/repo", opts)

	require.Error(t, err)
	assert.ErrorContains(t, err, "pr-7-x, pr-8-y")
	assert.ErrorContains(t, err, "reserved")
	assert.Empty(t, jjc.pushed)
	assert.Empty(t, ghc.created)
}

// The rejection costs nothing: it must come before the network fetch.
func TestSync_CreatePRs_RejectsPinBeforeFetch(t *testing.T) {
	jjc := &fakeJJ{}
	_, err := Sync(jjc, newFakeGH(), "/repo", Options{
		Fetch: true, CreatePRs: true, GHStackMode: "off", Bookmarks: []string{"pr-7-x"},
	})
	require.Error(t, err)
	assert.Zero(t, jjc.fetched)
}

// The user must be told which bookmarks an unscoped run left alone.
func TestSync_CreatePRs_ReportsSkippedPins(t *testing.T) {
	jjc := &fakeJJ{entries: []jj.LogEntry{
		{ChangeID: "cp", Bookmarks: []string{"pr-7-their-feature"}, Parents: []string{"trunk"}},
	}}
	res, err := Sync(jjc, newFakeGH(), "/repo", Options{DefaultBase: "main", CreatePRs: true, GHStackMode: "off"})
	require.NoError(t, err)
	assert.Equal(t, []string{"pr-7-their-feature"}, res.PinsSkipped)
}
