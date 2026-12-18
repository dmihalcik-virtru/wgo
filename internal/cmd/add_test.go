package cmd

import (
	"errors"
	"strconv"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/jira"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type wsAddCall struct{ name, dest, revset string }
type bmCreateCall struct{ name, revset string }

// fakeWSClient records calls — including the revsets, which the start point
// depends on — and lets tests seed pre-existing workspaces and bookmarks to
// exercise ensureWorkspaceAndBookmark's idempotency.
type fakeWSClient struct {
	workspaces []jj.Workspace
	bookmarks  []jj.Bookmark

	workspaceAdds   []wsAddCall
	bookmarkCreates []bmCreateCall
}

func (f *fakeWSClient) ListWorkspaces(string) ([]jj.Workspace, error) {
	return f.workspaces, nil
}

func (f *fakeWSClient) WorkspaceAdd(_, dest string, opts jj.WorkspaceAddOpts) error {
	f.workspaceAdds = append(f.workspaceAdds, wsAddCall{name: opts.Name, dest: dest, revset: opts.Revset})
	f.workspaces = append(f.workspaces, jj.Workspace{Name: opts.Name, Path: dest})
	return nil
}

func (f *fakeWSClient) BookmarkList(string, jj.BookmarkListOpts) ([]jj.Bookmark, error) {
	return f.bookmarks, nil
}

func (f *fakeWSClient) BookmarkCreate(_, name, revset string) error {
	f.bookmarkCreates = append(f.bookmarkCreates, bmCreateCall{name: name, revset: revset})
	f.bookmarks = append(f.bookmarks, jj.Bookmark{Name: name})
	return nil
}

func TestEnsureWorkspaceAndBookmarkIdempotent(t *testing.T) {
	f := &fakeWSClient{}
	const branch = "DSPX-3636-audiotel"

	// First run: nothing exists yet, so both are created.
	err := ensureWorkspaceAndBookmark(f, "/repo", branch, "/wt", "main@origin", "owner/repo")
	assert.NoError(t, err)
	assert.Len(t, f.workspaceAdds, 1)
	assert.Len(t, f.bookmarkCreates, 1)

	// Second run: both now exist, so neither is created again.
	err = ensureWorkspaceAndBookmark(f, "/repo", branch, "/wt", "main@origin", "owner/repo")
	assert.NoError(t, err)
	assert.Len(t, f.workspaceAdds, 1, "workspace should not be re-created")
	assert.Len(t, f.bookmarkCreates, 1, "bookmark should not be re-created")
}

// A bookmark left over from a rolled-back run (workspace forgotten but bookmark
// not deleted) must not cause a re-run to fail: the workspace is created, the
// bookmark is skipped.
func TestEnsureWorkspaceAndBookmarkOrphanBookmark(t *testing.T) {
	const branch = "DSPX-3636-audiotel"
	f := &fakeWSClient{bookmarks: []jj.Bookmark{{Name: branch}}}

	err := ensureWorkspaceAndBookmark(f, "/repo", branch, "/wt", "main@origin", "owner/repo")
	assert.NoError(t, err)
	assert.Len(t, f.workspaceAdds, 1)
	assert.Empty(t, f.bookmarkCreates, "existing bookmark should be left as-is")
}

// The start point must reach both mutations verbatim. Nothing asserted this
// before, which is why the unresolvable "main@origin" on a commitless remote
// went unnoticed.
func TestEnsureWorkspaceAndBookmarkUsesStartPoint(t *testing.T) {
	f := &fakeWSClient{}

	err := ensureWorkspaceAndBookmark(f, "/repo", "WGO-1-x", "/wt", "main@origin", "owner/repo")
	assert.NoError(t, err)
	assert.Equal(t, "main@origin", f.workspaceAdds[0].revset)
	assert.Equal(t, "main@origin", f.bookmarkCreates[0].revset)

	// `wgo to --on <parent>` passes a bare bookmark name rather than a remote
	// revset; it must be forwarded unchanged too.
	g := &fakeWSClient{}
	err = ensureWorkspaceAndBookmark(g, "/repo", "WGO-2-y", "/wt", "WGO-1-x", "owner/repo")
	assert.NoError(t, err)
	assert.Equal(t, "WGO-1-x", g.workspaceAdds[0].revset)
	assert.Equal(t, "WGO-1-x", g.bookmarkCreates[0].revset)
}

func TestIsJiraTicket(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{"DSPX-2674", true},
		{"A-1", true},
		{"FOO-123", true},
		{"dspx-2674", false},
		{"DSPX-", false},
		{"2674", false},
		{"DSPX2674", false},
		{"", false},
		{"DSPX-abc", false},
		{"dspx-ABC", false},
	}
	for _, tt := range tests {
		got := isJiraTicket(tt.input)
		assert.Equal(t, tt.want, got, "isJiraTicket(%q)", tt.input)
	}
}

func TestParseGitHubIssueRef(t *testing.T) {
	tests := []struct {
		input string
		owner string
		repo  string
		num   int
		ok    bool
		err   bool
	}{
		{"42", "", "", 42, true, false},
		{"#42", "", "", 42, true, false},
		{"gh-42", "", "", 42, true, false},
		{"owner/repo#42", "owner", "repo", 42, true, false},
		{"https://github.com/owner/repo/issues/42", "owner", "repo", 42, true, false},
		{"DSPX-42", "", "", 0, false, false},
		{"fix bug", "", "", 0, false, false},
		{"#0", "", "", 0, false, true},
		{"owner/repo#oops", "", "", 0, false, true},
		{"gh-nope", "", "", 0, false, true},
		{"https://github.com/../repo/issues/42", "", "", 0, false, true},
	}
	for _, tt := range tests {
		ref, ok, err := parseGitHubIssueRef(tt.input)
		if tt.err {
			require.Error(t, err, tt.input)
			continue
		}
		require.NoError(t, err, tt.input)
		assert.Equal(t, tt.ok, ok, tt.input)
		assert.Equal(t, tt.owner, ref.owner, tt.input)
		assert.Equal(t, tt.repo, ref.repo, tt.input)
		assert.Equal(t, tt.num, ref.number, tt.input)
	}
}

func TestParseRepoSpecs(t *testing.T) {
	tests := []struct {
		input string
		want  string // "" means the value must be rejected
	}{
		// short form
		{"virtru/platform", "virtru/platform"},
		{"virtru-corp/.github", "virtru-corp/.github"},
		{"owner/repo.with.dots", "owner/repo.with.dots"},
		// URLs, as copied out of a browser or a clone dialog
		{"https://github.com/virtru-corp/.github", "virtru-corp/.github"},
		{"https://github.com/virtru/platform.git", "virtru/platform"},
		{"https://github.com/virtru/platform/tree/main", "virtru/platform"},
		{"https://github.com/virtru/platform/pull/42", "virtru/platform"},
		{"git@github.com:virtru-corp/.github", "virtru-corp/.github"},
		{"git@github.com:virtru/platform.git", "virtru/platform"},
		// rejections: the old parser let the first of these through as
		// owner="https:", which is what produced a bogus clone
		{"https://gitlab.com/virtru/platform", ""},
		{"virtru", ""},
		{"virtru/platform/extra", ""},
		{"/platform", ""},
		{"virtru/", ""},
		{"", ""},
		{"owner/..", ""},
	}
	for _, tt := range tests {
		specs, err := parseRepoSpecs([]string{tt.input})
		if tt.want == "" {
			assert.Error(t, err, "parseRepoSpecs(%q) should have failed", tt.input)
			continue
		}
		if assert.NoError(t, err, "parseRepoSpecs(%q)", tt.input) {
			require.Len(t, specs, 1)
			assert.Equal(t, tt.want, specs[0].String(), "parseRepoSpecs(%q)", tt.input)
		}
	}
}

// A value that is only missing its scheme should say so by name, so the user
// can copy the fix straight out of the error.
func TestParseRepoSpecsSuggestsOwnerRepo(t *testing.T) {
	_, err := parseRepoSpecs([]string{"github.com/virtru-corp/.github"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "-r virtru-corp/.github")
}

func TestSlugTicketBranch(t *testing.T) {
	tests := []struct {
		ticket string
		desc   string
		want   string
	}{
		{"DSPX-123", "", "DSPX-123"},
		{"DSPX-123", "remove volume directive", "DSPX-123-remove-volume-directive"},
		{"DSPX-123", "fix the login bug", "DSPX-123-fix-the-login-bug"},
		// result must never end in a dash, capped at 60 chars
		{"DSPX-123", "a very long description that will be truncated at the sixty character limit", "DSPX-123-a-very-long-description-that-will-be-truncated-at-t"},
		// special characters are sanitized
		{"DSPX-1", "hello world!", "DSPX-1-hello-world"},
		// scratch workspaces carry no ticket prefix
		{"", "repro token refresh race", "repro-token-refresh-race"},
		{"", "a very long description that will be truncated at the sixty character limit", "a-very-long-description-that-will-be-truncated-at-the-sixty"},
		{"", "", ""},
	}
	for _, tt := range tests {
		got := slugTicketBranch(tt.ticket, tt.desc)
		assert.Equal(t, tt.want, got, "slugTicketBranch(%q, %q)", tt.ticket, tt.desc)
		if len(got) > 0 {
			assert.NotEqual(t, byte('-'), got[len(got)-1], "slugTicketBranch(%q, %q) = %q ends in dash", tt.ticket, tt.desc, got)
		}
	}
}

// --require-jira has nothing to fetch for a scratch workspace; rejecting it up
// front keeps a typo'd ticket ID from quietly creating untracked workspaces.
func TestAddScratchRejectsRequireJira(t *testing.T) {
	addRequireJira = true
	t.Cleanup(func() { addRequireJira = false })

	err := addWithWorktree("", "repro race", []string{"virtru/wgo"}, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--require-jira needs a ticket ID")
}

func TestTruncateSlug(t *testing.T) {
	tests := []struct {
		input  string
		maxLen int
		want   string
	}{
		{"short", 30, "short"},
		{"exactly-ten", 11, "exactly-ten"},
		{"DSPX-123-remove-volume-directive", 20, "DSPX-123-remove"},
		// truncates at last dash boundary
		{"abc-def-ghi", 8, "abc-def"},
		// no dash in range: raw truncation
		{"abcdefghij", 5, "abcde"},
		// trailing dash trimmed after raw truncation
		{"abc-defgh", 4, "abc"},
	}
	for _, tt := range tests {
		got := truncateSlug(tt.input, tt.maxLen)
		assert.Equal(t, tt.want, got, "truncateSlug(%q, %d)", tt.input, tt.maxLen)
	}
}

// fakeTrunkClient scripts CountRevset results and records the mutations
// ensureTrunk performs, so the bootstrap sequence can be asserted without a jj
// binary.
type fakeTrunkClient struct {
	count    int
	countErr error
	clean    bool
	pushErr  error

	probed      []string
	describedAs []string
	newCalls    int
	bookmarkSet []bmCreateCall
	pushed      []jj.PushOpts
}

func newFakeTrunkClient(count int) *fakeTrunkClient {
	return &fakeTrunkClient{count: count, clean: true}
}

func (f *fakeTrunkClient) CountRevset(_, revset string) (int, error) {
	f.probed = append(f.probed, revset)
	return f.count, f.countErr
}

func (f *fakeTrunkClient) IsClean(string) (bool, []string, error) {
	return f.clean, nil, nil
}

func (f *fakeTrunkClient) Describe(_, msg string) error {
	f.describedAs = append(f.describedAs, msg)
	return nil
}

func (f *fakeTrunkClient) CurrentChange(string) (jj.Change, error) {
	return jj.Change{CommitID: "deadbeef"}, nil
}

func (f *fakeTrunkClient) New(string, string, string) error {
	f.newCalls++
	return nil
}

func (f *fakeTrunkClient) BookmarkSet(_, name, revset string, _ bool) error {
	f.bookmarkSet = append(f.bookmarkSet, bmCreateCall{name: name, revset: revset})
	return nil
}

func (f *fakeTrunkClient) GitPush(_ string, opts jj.PushOpts) (jj.PushResult, error) {
	f.pushed = append(f.pushed, opts)
	return jj.PushResult{}, f.pushErr
}

// mutated reports whether ensureTrunk authored or pushed anything.
func (f *fakeTrunkClient) mutated() bool {
	return len(f.describedAs) > 0 || f.newCalls > 0 || len(f.bookmarkSet) > 0 || len(f.pushed) > 0
}

func TestEnsureTrunkNoopWhenTrunkExists(t *testing.T) {
	f := newFakeTrunkClient(1)

	assert.NoError(t, ensureTrunk(f, "/repo", "main", "owner/repo"))
	assert.False(t, f.mutated(), "a repo that already has a trunk must be left alone")
	assert.Equal(t, []string{`remote_bookmarks(exact:"main", exact:"origin")`}, f.probed)
}

// A probe that errors is a jj problem, not evidence of an empty remote. Degrade
// to the pre-existing behaviour so jj's own diagnostic surfaces downstream
// rather than being masked by an unexpected bootstrap commit.
func TestEnsureTrunkProbeErrorIsNoop(t *testing.T) {
	f := newFakeTrunkClient(0)
	f.countErr = errors.New("jj exploded")

	assert.NoError(t, ensureTrunk(f, "/repo", "main", "owner/repo"))
	assert.False(t, f.mutated())
}

func TestEnsureTrunkBootstrapsEmptyRepo(t *testing.T) {
	f := newFakeTrunkClient(0)

	assert.NoError(t, ensureTrunk(f, "/repo", "main", "owner/repo"))
	assert.Equal(t, []string{trunkBootstrapMessage}, f.describedAs)
	assert.Equal(t, 1, f.newCalls, "working copy must be left clean")
	assert.Equal(t, []bmCreateCall{{name: "main", revset: "deadbeef"}}, f.bookmarkSet)
	assert.Equal(t, []jj.PushOpts{{Bookmarks: []string{"main"}, AllowNew: true}}, f.pushed)
}

// The default branch is whatever GitHub reports; do not hard-code "main".
func TestEnsureTrunkHonoursNonMainDefaultBranch(t *testing.T) {
	f := newFakeTrunkClient(0)

	assert.NoError(t, ensureTrunk(f, "/repo", "trunk", "owner/repo"))
	assert.Equal(t, []string{`remote_bookmarks(exact:"trunk", exact:"origin")`}, f.probed)
	assert.Equal(t, "trunk", f.bookmarkSet[0].name)
	assert.Equal(t, []string{"trunk"}, f.pushed[0].Bookmarks)
}

// `jj describe` would silently fold uncommitted user work into the bootstrap
// commit, so refuse rather than risk it.
func TestEnsureTrunkRefusesDirtyWorkingCopy(t *testing.T) {
	f := newFakeTrunkClient(0)
	f.clean = false

	err := ensureTrunk(f, "/repo", "main", "owner/repo")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "dirty")
	assert.False(t, f.mutated())
}

func TestEnsureTrunkToleratesNothingToPush(t *testing.T) {
	f := newFakeTrunkClient(0)
	f.pushErr = jj.ErrNothingToPush

	assert.NoError(t, ensureTrunk(f, "/repo", "main", "owner/repo"))
}

func TestEnsureTrunkPushFailureIsFatal(t *testing.T) {
	f := newFakeTrunkClient(0)
	f.pushErr = errors.New("403 Forbidden")

	err := ensureTrunk(f, "/repo", "main", "owner/repo")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "git push --bookmark main", "error should name the retry command")
}

func TestRemoteBookmarkRevset(t *testing.T) {
	tests := []struct {
		branch, remote, want string
	}{
		{"main", "origin", `remote_bookmarks(exact:"main", exact:"origin")`},
		{"release/1.0", "origin", `remote_bookmarks(exact:"release/1.0", exact:"origin")`},
		{"main", "upstream", `remote_bookmarks(exact:"main", exact:"upstream")`},
		{`we"ird`, "origin", `remote_bookmarks(exact:"we\"ird", exact:"origin")`},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, remoteBookmarkRevset(tt.branch, tt.remote))
	}
}

// --- Jira enrichment ---

// withStubJiraGetIssue swaps the jiraGetIssue seam for the duration of a test.
func withStubJiraGetIssue(t *testing.T, issue *jira.Issue, err error) {
	t.Helper()
	prev := jiraGetIssue
	jiraGetIssue = func(string) (*jira.Issue, error) { return issue, err }
	t.Cleanup(func() { jiraGetIssue = prev })
}

func jiraIssue(summary, description, priority string) *jira.Issue {
	i := &jira.Issue{}
	i.Fields.Summary = summary
	i.Fields.Description = []byte(strconv.Quote(description))
	i.Fields.Priority.Name = priority
	return i
}

func TestFetchJiraEnrichmentUsesJiraFields(t *testing.T) {
	withStubJiraGetIssue(t, jiraIssue("Streaming codec for NanoTDF", "Long ticket body.", "High"), nil)

	title, desc, priority, enriched := fetchJiraEnrichment("DSPX-4499", "streaming codec", true)

	assert.True(t, enriched)
	assert.Equal(t, "Streaming codec for NanoTDF", title)
	assert.Equal(t, "Long ticket body.", desc)
	assert.Equal(t, "High", priority)
}

// The old code inferred success by comparing the result against the fallback,
// so a ticket whose summary matched what the user typed was indistinguishable
// from a failed fetch. enriched must report the fetch, not the values.
func TestFetchJiraEnrichmentSucceedsWhenJiraMatchesFallback(t *testing.T) {
	withStubJiraGetIssue(t, jiraIssue("streaming codec", "streaming codec", ""), nil)

	title, desc, _, enriched := fetchJiraEnrichment("DSPX-4499", "streaming codec", true)

	assert.True(t, enriched, "identical values are still a successful fetch")
	assert.Equal(t, "streaming codec", title)
	assert.Equal(t, "streaming codec", desc)
}

func TestFetchJiraEnrichmentFallsBackAndReportsFailure(t *testing.T) {
	withStubJiraGetIssue(t, nil, errors.New("unauthorized"))

	title, desc, priority, enriched := fetchJiraEnrichment("DSPX-4499", "streaming codec", true)

	assert.False(t, enriched)
	assert.Equal(t, "streaming codec", title)
	assert.Equal(t, "streaming codec", desc)
	assert.Empty(t, priority, "no priority should be invented on failure")
}

// An empty Jira summary or description must not blank out the spec.
func TestFetchJiraEnrichmentFallsBackPerField(t *testing.T) {
	withStubJiraGetIssue(t, jiraIssue("", "", "Low"), nil)

	title, desc, priority, enriched := fetchJiraEnrichment("DSPX-4499", "streaming codec", true)

	assert.True(t, enriched)
	assert.Equal(t, "streaming codec", title)
	assert.Equal(t, "streaming codec", desc)
	assert.Equal(t, "Low", priority)
}

// --- Jira preflight ---

func TestJiraPreflightReadyWhenAuthenticated(t *testing.T) {
	called := false
	ready, err := jiraPreflight("DSPX-4499", false, false, func() error { called = true; return nil })

	assert.NoError(t, err)
	assert.True(t, ready)
	assert.True(t, called)
}

func TestJiraPreflightRequireJiraIsFatal(t *testing.T) {
	ready, err := jiraPreflight("DSPX-4499", false, true, func() error {
		return errors.New("twg jira not authenticated")
	})

	require.Error(t, err, "--require-jira must abort before any repo is touched")
	assert.False(t, ready)
	assert.Contains(t, err.Error(), "DSPX-4499")
	assert.Contains(t, err.Error(), "not authenticated")
}

func TestJiraPreflightDegradesWithoutRequireJira(t *testing.T) {
	ready, err := jiraPreflight("DSPX-4499", false, false, func() error {
		return errors.New("twg jira not authenticated")
	})

	assert.NoError(t, err, "a Jira outage must not block worktree creation")
	assert.False(t, ready, "a failed probe must suppress the duplicate enrichment warning")
}

// --no-spec has nothing to enrich, so the probe should not spend an twg call.
func TestJiraPreflightSkippedWithNoSpec(t *testing.T) {
	ready, err := jiraPreflight("DSPX-4499", true, true, func() error {
		t.Fatal("auth check must not run when --no-spec is set")
		return nil
	})

	assert.NoError(t, err)
	assert.False(t, ready)
}
