package review

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/github"
	"github.com/dmihalcik-virtru/wgo/internal/jira"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeGitHubAPI struct {
	me           string
	issueResults map[string]*GHSearchIssuesResp
	commitRes    *GHSearchCommitsResp
	gqlHandler   func(query string) ([]json.RawMessage, []github.GraphQLError, error)
	userTeams    []GHTeam
	orgTeams     map[string][]GHTeam
	teamMembers  map[string][]GHUser
	releases     map[string][]GHRelease
	searchCalls  int
}

func (f *fakeGitHubAPI) CurrentUser(context.Context) (string, error) {
	return f.me, nil
}

func (f *fakeGitHubAPI) SearchIssues(_ context.Context, query string, _ int) (*GHSearchIssuesResp, error) {
	f.searchCalls++
	for prefix, resp := range f.issueResults {
		if strings.HasPrefix(query, prefix) {
			return resp, nil
		}
	}
	return &GHSearchIssuesResp{}, nil
}

func (f *fakeGitHubAPI) SearchCommits(_ context.Context, _ string, _ int) (*GHSearchCommitsResp, error) {
	f.searchCalls++
	if f.commitRes != nil {
		return f.commitRes, nil
	}
	return &GHSearchCommitsResp{}, nil
}

func (f *fakeGitHubAPI) GraphQLNodes(_ context.Context, query string) ([]json.RawMessage, []github.GraphQLError, error) {
	if f.gqlHandler != nil {
		return f.gqlHandler(query)
	}
	return nil, nil, nil
}

func (f *fakeGitHubAPI) UserTeams(context.Context) ([]GHTeam, error) { return f.userTeams, nil }
func (f *fakeGitHubAPI) OrgTeams(_ context.Context, org string) ([]GHTeam, error) {
	return f.orgTeams[org], nil
}
func (f *fakeGitHubAPI) TeamMembers(_ context.Context, org, slug string) ([]GHUser, error) {
	return f.teamMembers[org+"/"+slug], nil
}
func (f *fakeGitHubAPI) RepoReleases(_ context.Context, repo string) ([]GHRelease, error) {
	return f.releases[repo], nil
}

type fakeJiraAPI struct {
	site     string
	keys     map[string][]string
	issues   map[string]string
	discover jira.FieldIDs
	err      error
}

func (f *fakeJiraAPI) SiteHost(context.Context) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	return f.site, nil
}

func (f *fakeJiraAPI) SearchKeys(_ context.Context, jql string) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	for needle, ks := range f.keys {
		if strings.Contains(jql, needle) {
			return ks, nil
		}
	}
	return nil, nil
}

func (f *fakeJiraAPI) BulkGet(_ context.Context, keys []string, _ string) ([]jira.BulkIssueResult, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := make([]jira.BulkIssueResult, 0, len(keys))
	for _, k := range keys {
		if raw, ok := f.issues[k]; ok {
			out = append(out, jira.BulkIssueResult{Input: k, Data: json.RawMessage(raw)})
		} else {
			out = append(out, jira.BulkIssueResult{Input: k, Err: errors.New("not found")})
		}
	}
	return out, nil
}

func (f *fakeJiraAPI) DiscoverFields(context.Context, string) (jira.FieldIDs, error) {
	return f.discover, nil
}

type fakeLocalAPI struct {
	data LocalContextData
}

func (f fakeLocalAPI) Collect(_, _, _ time.Time) (LocalContextData, []string) {
	return f.data, nil
}

func TestCollectEndToEndAndGraphCompat(t *testing.T) {
	zero := time.Duration(0)
	bots, err := CompileBotMatcher(nil, []string{`^acme-internal$`})
	require.NoError(t, err)

	gh := &fakeGitHubAPI{
		me: "dana",
		issueResults: map[string]*GHSearchIssuesResp{
			"author:dana is:pr": {
				TotalCount: 1,
				Items: []GHSearchIssue{{
					HTMLURL:       "https://github.com/acme/api/pull/10",
					NodeID:        "PR_10",
					RepositoryURL: "https://api.github.com/repos/acme/api",
					Number:        10,
					Title:         "feat(TEAM-1): add streaming API",
					State:         "open", // stale search snapshot; GraphQL says MERGED
					User: &struct {
						Login string `json:"login"`
					}{Login: "dana"},
					CreatedAt: "2026-03-01T10:00:00Z",
				}},
			},
			"reviewed-by:dana": {
				TotalCount: 2,
				Items: []GHSearchIssue{
					{
						HTMLURL:       "https://github.com/acme/api/pull/20",
						NodeID:        "PR_20",
						RepositoryURL: "https://api.github.com/repos/acme/api",
						Number:        20,
						Title:         "fix: old review",
						State:         "closed",
						User: &struct {
							Login string `json:"login"`
						}{Login: "alice"},
						CreatedAt: "2025-11-01T00:00:00Z",
					},
					{
						HTMLURL:       "https://github.com/acme/api/pull/21",
						NodeID:        "PR_21",
						RepositoryURL: "https://api.github.com/repos/acme/api",
						Number:        21,
						Title:         "feat: in-period review",
						State:         "closed",
						User: &struct {
							Login string `json:"login"`
						}{Login: "bob"},
						CreatedAt: "2026-03-05T00:00:00Z",
					},
				},
			},
		},
		gqlHandler: func(query string) ([]json.RawMessage, []github.GraphQLError, error) {
			switch {
			case strings.Contains(query, "reviewThreads"):
				return []json.RawMessage{json.RawMessage(`{
					"id":"PR_10","url":"https://github.com/acme/api/pull/10","state":"MERGED",
					"isDraft":false,"createdAt":"2026-03-01T10:00:00Z","mergedAt":"2026-03-02T10:00:00Z","closedAt":"2026-03-02T10:00:00Z",
					"additions":120,"deletions":30,"changedFiles":6,"headRefName":"team-1-stream","baseRefName":"main",
					"body":"Implements TEAM-1 and ignores ML-KEM-768",
					"commits":{"totalCount":3},
					"reviewThreads":{"totalCount":2,"nodes":[
						{"comments":{"nodes":[{"author":{"login":"alice"}}]}},
						{"comments":{"nodes":[{"author":{"login":"acme-internal"}}]}}
					]},
					"reviews":{"totalCount":2,"nodes":[
						{"author":{"login":"alice"},"state":"APPROVED","submittedAt":"2026-03-02T09:00:00Z"},
						{"author":{"login":"acme-internal"},"state":"COMMENTED","submittedAt":"2026-03-01T11:00:00Z"}
					]},
					"closingIssuesReferences":{"nodes":[]}
				}`)}, nil, nil
			case strings.Contains(query, "CROSS_REFERENCED_EVENT"):
				return []json.RawMessage{json.RawMessage(`{
					"id":"PR_10",
					"timelineItems":{"filteredCount":1,"nodes":[{
						"createdAt":"2026-03-10T00:00:00Z",
						"source":{"__typename":"PullRequest","url":"https://github.com/acme/api/pull/30","title":"feat: build on streaming","state":"MERGED","mergedAt":"2026-03-11T00:00:00Z","author":{"login":"bob"}}
					}]}
				}`)}, nil, nil
			default:
				return []json.RawMessage{
					json.RawMessage(`{"id":"PR_20","state":"MERGED","reviews":{"totalCount":1,"nodes":[{"state":"APPROVED","submittedAt":"2025-11-02T00:00:00Z","comments":{"totalCount":0}}]}}`),
					json.RawMessage(`{"id":"PR_21","state":"MERGED","mergedAt":"2026-03-06T00:00:00Z","additions":40,"deletions":10,"changedFiles":2,"reviews":{"totalCount":1,"nodes":[{"state":"APPROVED","submittedAt":"2026-03-06T00:00:00Z","comments":{"totalCount":3}}]}}`),
				}, nil, nil
			}
		},
		userTeams: []GHTeam{{Slug: "core", Organization: struct {
			Login string `json:"login"`
		}{Login: "acme"}}},
		orgTeams: map[string][]GHTeam{
			"acme": {
				{Slug: "core"},
				{Slug: "platform"},
			},
		},
		teamMembers: map[string][]GHUser{
			"acme/core":     {{Login: "dana"}, {Login: "alice"}},
			"acme/platform": {{Login: "bob"}},
		},
		releases: map[string][]GHRelease{
			"acme/api": {{
				HTMLURL:     "https://github.com/acme/api/releases/tag/v1.0.0",
				TagName:     "v1.0.0",
				PublishedAt: "2026-03-20T00:00:00Z",
				Author:      &GHUser{Login: "dana"},
			}},
		},
	}

	japi := &fakeJiraAPI{
		site:     "acme.atlassian.net",
		discover: jira.FieldIDs{StoryPoints: "customfield_10016", Sprint: "customfield_10020"},
		keys: map[string][]string{
			"resolved >=": {"TEAM-1"},
		},
		issues: map[string]string{
			"TEAM-1": `{
				"key":"TEAM-1","summary":"Streaming API","issuetype":{"name":"Story"},
				"status":{"name":"Done","statusCategory":{"key":"done"}},"resolution":{"name":"Done"},
				"created":"2026-02-20T00:00:00Z","resolutiondate":"2026-03-03T00:00:00Z",
				"parent":{"key":"TEAM-100","fields":{"summary":"Streaming Epic","issuetype":{"name":"Epic"}}},
				"components":[{"name":"api"}],"labels":["q1"],"customfield_10016":5,
				"customfield_10020":[{"name":"Sprint 10"}]
			}`,
			"TEAM-100": `{
				"key":"TEAM-100","summary":"Streaming Epic","issuetype":{"name":"Epic"},
				"status":{"name":"In Progress","statusCategory":{"key":"indeterminate"}}
			}`,
		},
	}

	loc := fakeLocalAPI{data: LocalContextData{
		Repos:         []string{"https://github.com/acme/api", "https://github.com/acme/unworked"},
		ContribWindow: "last 5 weeks",
	}}

	cacheDir := t.TempDir()
	res, err := Collect(context.Background(), CollectOptions{
		CacheDir:    cacheDir,
		Since:       d(2026, time.March, 1),
		Until:       d(2026, time.March, 31),
		Label:       "2026-03",
		Bots:        bots,
		SearchPause: &zero,
		Now:         func() time.Time { return d(2026, time.April, 5) },
		GitHub:      gh,
		Jira:        japi,
		Local:       loc,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, res.Errors)
	assert.Equal(t, 1, res.Counts["pr_authored"])
	assert.Equal(t, 1, res.Counts["pr_reviewed"], "old 2025 review must be excluded")
	assert.Equal(t, 1, res.Counts["jira"])
	assert.Equal(t, 1, res.Counts["release"])

	// Verify the run loads directly into review.Load + review.BuildWithOptions.
	run, err := Load(res.RunDir)
	require.NoError(t, err)
	assert.Equal(t, "dana", run.Me)
	assert.Equal(t, []string{"acme/core"}, run.People.MyTeams)
	assert.NotContains(t, run.People.Counterparts, "acme-internal", "org bot must be excluded from counterparts")
	assert.Contains(t, run.People.Counterparts, "alice")
	assert.Contains(t, run.People.Counterparts, "bob")

	g := BuildWithOptions(run, BuildOptions{Bots: bots})
	assert.True(t, node(t, g, "person:acme-internal").Bot)
	assert.False(t, node(t, g, "person:alice").Outside)
	assert.True(t, node(t, g, "person:bob").Outside)
	assert.Equal(t, "https://acme.atlassian.net/browse/TEAM-1", node(t, g, "ticket:TEAM-1").URL)

	// Re-running without --refresh hits the closed-month cache for March (only
	// open April is re-searched: 5 queries instead of 10).
	prevCalls := gh.searchCalls
	assert.Equal(t, 10, prevCalls, "first run searches both March and April (5 queries each)")
	_, err = Collect(context.Background(), CollectOptions{
		CacheDir:    cacheDir,
		Since:       d(2026, time.March, 1),
		Until:       d(2026, time.March, 31),
		Label:       "2026-03",
		Bots:        bots,
		SearchPause: &zero,
		Now:         func() time.Time { return d(2026, time.April, 5) },
		GitHub:      gh,
		Jira:        japi,
		Local:       loc,
	})
	require.NoError(t, err)
	assert.Equal(t, prevCalls+5, gh.searchCalls, "closed March comes from raw cache; only open April is re-queried")
}

func TestCollectGraphQLPartialErrorAndJiraDegradation(t *testing.T) {
	zero := time.Duration(0)
	gh := &fakeGitHubAPI{
		me: "dana",
		issueResults: map[string]*GHSearchIssuesResp{
			"author:dana is:pr": {
				TotalCount: 2,
				Items: []GHSearchIssue{
					{HTMLURL: "https://github.com/o/r/pull/1", NodeID: "A", RepositoryURL: "https://api.github.com/repos/o/r", Number: 1, Title: "one", State: "closed", CreatedAt: "2026-03-01T00:00:00Z"},
					{HTMLURL: "https://github.com/o/r/pull/2", NodeID: "B", RepositoryURL: "https://api.github.com/repos/o/r", Number: 2, Title: "two", State: "open", CreatedAt: "2026-03-02T00:00:00Z"},
				},
			},
		},
		gqlHandler: func(query string) ([]json.RawMessage, []github.GraphQLError, error) {
			if strings.Contains(query, "reviewThreads") {
				return []json.RawMessage{
					json.RawMessage(`{"id":"A","state":"MERGED","mergedAt":"2026-03-02T00:00:00Z","additions":10,"deletions":2,"changedFiles":1}`),
					json.RawMessage(`null`),
				}, []github.GraphQLError{{Type: "FORBIDDEN", Path: []any{"nodes", float64(1)}, Message: "SAML"}}, nil
			}
			return nil, nil, nil
		},
	}

	res, err := Collect(context.Background(), CollectOptions{
		CacheDir:    t.TempDir(),
		Since:       d(2026, time.March, 1),
		Until:       d(2026, time.March, 31),
		Label:       "2026-partial",
		Sources:     map[string]bool{"github": true, "jira": true},
		SearchPause: &zero,
		Now:         func() time.Time { return d(2026, time.March, 20) },
		GitHub:      gh,
		Jira:        &fakeJiraAPI{err: errors.New("twg not installed")},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, res.Unenriched)
	assert.GreaterOrEqual(t, res.Errors, 2, "should capture both GraphQL partial error and Jira failures")
}
