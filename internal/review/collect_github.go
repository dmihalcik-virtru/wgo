package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/github"
)

// GitHubAPI is the minimal read-only GitHub interface needed by Collector.
type GitHubAPI interface {
	CurrentUser(ctx context.Context) (string, error)
	SearchIssues(ctx context.Context, query string, page int) (*GHSearchIssuesResp, error)
	SearchCommits(ctx context.Context, query string, page int) (*GHSearchCommitsResp, error)
	GraphQLNodes(ctx context.Context, query string) ([]json.RawMessage, []github.GraphQLError, error)
	UserTeams(ctx context.Context) ([]GHTeam, error)
	OrgTeams(ctx context.Context, org string) ([]GHTeam, error)
	TeamMembers(ctx context.Context, org, slug string) ([]GHUser, error)
	RepoReleases(ctx context.Context, repo string) ([]GHRelease, error)
}

// GHSearchIssuesResp models GET /search/issues.
type GHSearchIssuesResp struct {
	TotalCount        int             `json:"total_count"`
	IncompleteResults bool            `json:"incomplete_results"`
	Items             []GHSearchIssue `json:"items"`
}

// GHSearchIssue models one item from GET /search/issues.
type GHSearchIssue struct {
	HTMLURL       string `json:"html_url"`
	NodeID        string `json:"node_id"`
	RepositoryURL string `json:"repository_url"`
	Number        int    `json:"number"`
	Title         string `json:"title"`
	State         string `json:"state"`
	User          *struct {
		Login string `json:"login"`
	} `json:"user"`
	CreatedAt   string `json:"created_at"`
	ClosedAt    string `json:"closed_at"`
	PullRequest *struct {
		MergedAt string `json:"merged_at"`
	} `json:"pull_request"`
	Comments int `json:"comments"`
	Labels   []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

// GHSearchCommitsResp models GET /search/commits.
type GHSearchCommitsResp struct {
	TotalCount        int              `json:"total_count"`
	IncompleteResults bool             `json:"incomplete_results"`
	Items             []GHSearchCommit `json:"items"`
}

// GHSearchCommit models one item from GET /search/commits.
type GHSearchCommit struct {
	HTMLURL    string `json:"html_url"`
	SHA        string `json:"sha"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Date string `json:"date"`
		} `json:"author"`
	} `json:"commit"`
}

// GHTeam models a GitHub team from /user/teams or /orgs/{org}/teams.
type GHTeam struct {
	Slug         string `json:"slug"`
	Organization struct {
		Login string `json:"login"`
	} `json:"organization"`
}

// GHUser models a GitHub user object.
type GHUser struct {
	Login string `json:"login"`
}

// GHRelease models a GitHub release from /repos/{repo}/releases.
type GHRelease struct {
	HTMLURL     string  `json:"html_url"`
	Name        string  `json:"name"`
	TagName     string  `json:"tag_name"`
	PublishedAt string  `json:"published_at"`
	Author      *GHUser `json:"author"`
}

// DefaultGitHubAPI wraps *github.CLIClient with rate-limit retry handling.
type DefaultGitHubAPI struct {
	Client *github.CLIClient
	Logf   func(string, ...any)
	Sleep  func(ctx context.Context, d time.Duration) error
}

// NewDefaultGitHubAPI constructs a GitHubAPI backed by internal/github.
func NewDefaultGitHubAPI(logf func(string, ...any)) *DefaultGitHubAPI {
	return &DefaultGitHubAPI{
		Client: github.NewClient(),
		Logf:   logf,
		Sleep:  sleepContext,
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (g *DefaultGitHubAPI) sleep(ctx context.Context, d time.Duration) error {
	if g.Sleep != nil {
		return g.Sleep(ctx, d)
	}
	return sleepContext(ctx, d)
}

func (g *DefaultGitHubAPI) withRetry(ctx context.Context, fn func() error) error {
	const maxAttempts = 5
	for attempt := 0; attempt < maxAttempts; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		var rl *github.RateLimitError
		if errors.As(err, &rl) && attempt < maxAttempts-1 {
			wait := time.Duration(30*(attempt+1)) * time.Second
			if !rl.ResetAt.IsZero() {
				if d := time.Until(rl.ResetAt) + time.Second; d > 0 && d < 3*time.Minute {
					wait = d
				}
			}
			if g.Logf != nil {
				g.Logf("  rate limited; sleeping %s", wait.Round(time.Second))
			}
			if serr := g.sleep(ctx, wait); serr != nil {
				return serr
			}
			continue
		}
		return err
	}
	return nil
}

func (g *DefaultGitHubAPI) CurrentUser(ctx context.Context) (string, error) {
	var user struct {
		Login string `json:"login"`
	}
	err := g.withRetry(ctx, func() error {
		return g.Client.GetJSONContext(ctx, "/user", &user)
	})
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(user.Login) == "" {
		return "", fmt.Errorf("github /user returned empty login")
	}
	return strings.TrimSpace(user.Login), nil
}

func (g *DefaultGitHubAPI) SearchIssues(ctx context.Context, query string, page int) (*GHSearchIssuesResp, error) {
	endpoint := "/search/issues?q=" + url.QueryEscape(query) + "&per_page=100&page=" + strconv.Itoa(page)
	var out GHSearchIssuesResp
	err := g.withRetry(ctx, func() error {
		return g.Client.GetJSONContext(ctx, endpoint, &out)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (g *DefaultGitHubAPI) SearchCommits(ctx context.Context, query string, page int) (*GHSearchCommitsResp, error) {
	endpoint := "/search/commits?q=" + url.QueryEscape(query) + "&per_page=100&page=" + strconv.Itoa(page)
	var out GHSearchCommitsResp
	err := g.withRetry(ctx, func() error {
		return g.Client.GetJSONContext(ctx, endpoint, &out)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (g *DefaultGitHubAPI) GraphQLNodes(ctx context.Context, query string) ([]json.RawMessage, []github.GraphQLError, error) {
	var resp struct {
		Nodes []json.RawMessage `json:"nodes"`
	}
	var gqlErrs []github.GraphQLError
	err := g.withRetry(ctx, func() error {
		resp.Nodes = nil
		gqlErrs = nil
		err := g.Client.GraphQL(ctx, query, nil, &resp)
		var ge *github.GraphQLErrors
		if errors.As(err, &ge) {
			if ge.NoData {
				return err
			}
			gqlErrs = ge.Errors
			return nil
		}
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return resp.Nodes, gqlErrs, nil
}

func (g *DefaultGitHubAPI) UserTeams(ctx context.Context) ([]GHTeam, error) {
	var raw []json.RawMessage
	err := g.withRetry(ctx, func() error {
		var rerr error
		raw, rerr = g.Client.GetPaginatedJSONContext(ctx, "/user/teams?per_page=100")
		return rerr
	})
	if err != nil {
		return nil, err
	}
	return decodeRawSlice[GHTeam](raw)
}

func (g *DefaultGitHubAPI) OrgTeams(ctx context.Context, org string) ([]GHTeam, error) {
	var raw []json.RawMessage
	err := g.withRetry(ctx, func() error {
		var rerr error
		raw, rerr = g.Client.GetPaginatedJSONContext(ctx, "/orgs/"+url.PathEscape(org)+"/teams?per_page=100")
		return rerr
	})
	if err != nil {
		return nil, err
	}
	return decodeRawSlice[GHTeam](raw)
}

func (g *DefaultGitHubAPI) TeamMembers(ctx context.Context, org, slug string) ([]GHUser, error) {
	var raw []json.RawMessage
	endpoint := "/orgs/" + url.PathEscape(org) + "/teams/" + url.PathEscape(slug) + "/members?per_page=100"
	err := g.withRetry(ctx, func() error {
		var rerr error
		raw, rerr = g.Client.GetPaginatedJSONContext(ctx, endpoint)
		return rerr
	})
	if err != nil {
		return nil, err
	}
	return decodeRawSlice[GHUser](raw)
}

func (g *DefaultGitHubAPI) RepoReleases(ctx context.Context, repo string) ([]GHRelease, error) {
	var raw []json.RawMessage
	err := g.withRetry(ctx, func() error {
		var rerr error
		raw, rerr = g.Client.GetPaginatedJSONContext(ctx, "/repos/"+repo+"/releases?per_page=100")
		return rerr
	})
	if err != nil {
		return nil, err
	}
	return decodeRawSlice[GHRelease](raw)
}

func decodeRawSlice[T any](raw []json.RawMessage) ([]T, error) {
	out := make([]T, 0, len(raw))
	for _, r := range raw {
		var item T
		if err := json.Unmarshal(r, &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}
