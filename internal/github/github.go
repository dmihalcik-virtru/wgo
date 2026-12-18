// Package github provides GitHub URL parsing and a REST API client.
//
// The client talks directly to https://api.github.com over HTTPS instead of
// shelling out to the gh CLI. Auth credentials come from the GITHUB_TOKEN
// environment variable, falling back to `gh auth token` for the credential
// bootstrap (the only retained shell-out to gh).
package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/jj"

	"github.com/dmihalcik-virtru/wgo/models"
)

// URLType represents the type of GitHub URL.
type URLType int

const (
	URLTypePR     URLType = iota // Pull request URL
	URLTypeBranch                // Branch/tree URL
	URLTypeIssue                 // Issue URL
)

// ParsedURL contains the parsed components of a GitHub URL.
type ParsedURL struct {
	Owner      string
	Repo       string
	Type       URLType
	Identifier string // PR number, branch name, or issue number
}

// ParseGitHubURL parses a GitHub URL into its components.
func ParseGitHubURL(rawURL string) (*ParsedURL, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}

	if u.Host != "github.com" && u.Host != "www.github.com" {
		return nil, fmt.Errorf("not a GitHub URL: %s", u.Host)
	}

	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 {
		return nil, fmt.Errorf("URL must include owner and repo: %s", rawURL)
	}

	owner := parts[0]
	repo := strings.TrimSuffix(parts[1], ".git")

	if len(parts) == 2 {
		return &ParsedURL{
			Owner:      owner,
			Repo:       repo,
			Type:       URLTypeBranch,
			Identifier: "", // empty means default branch
		}, nil
	}

	switch parts[2] {
	case "pull":
		if len(parts) < 4 {
			return nil, fmt.Errorf("PR URL missing number: %s", rawURL)
		}
		if _, err := strconv.Atoi(parts[3]); err != nil {
			return nil, fmt.Errorf("invalid PR number: %s", parts[3])
		}
		return &ParsedURL{
			Owner:      owner,
			Repo:       repo,
			Type:       URLTypePR,
			Identifier: parts[3],
		}, nil

	case "tree":
		if len(parts) < 4 {
			return nil, fmt.Errorf("branch URL missing branch name: %s", rawURL)
		}
		branch := strings.Join(parts[3:], "/")
		return &ParsedURL{
			Owner:      owner,
			Repo:       repo,
			Type:       URLTypeBranch,
			Identifier: branch,
		}, nil

	case "issues":
		if len(parts) < 4 {
			return nil, fmt.Errorf("issue URL missing number: %s", rawURL)
		}
		if _, err := strconv.Atoi(parts[3]); err != nil {
			return nil, fmt.Errorf("invalid issue number: %s", parts[3])
		}
		return &ParsedURL{
			Owner:      owner,
			Repo:       repo,
			Type:       URLTypeIssue,
			Identifier: parts[3],
		}, nil

	default:
		return nil, fmt.Errorf("unsupported GitHub URL type: %s", parts[2])
	}
}

// PRBranch returns the head branch name for a pull request.
func PRBranch(owner, repo string, number int) (string, error) {
	c := defaultClient()
	pr, err := c.fetchPR(owner+"/"+repo, number)
	if err != nil {
		return "", fmt.Errorf("get PR #%d head branch: %w", number, err)
	}
	if pr.Head.Ref == "" {
		return "", fmt.Errorf("github returned empty head branch for PR #%d", number)
	}
	return pr.Head.Ref, nil
}

// PRHeadInfo bundles the bits of a PR's head ref we need to fetch it into a
// local jj repo: the branch name on the head repo, the head commit OID, and
// the slug of the head repository (which differs from the base repo for
// fork PRs).
type PRHeadInfo struct {
	Ref      string // headRefName, the branch on the head repo
	BaseRef  string // baseRefName, the target branch on the base repo
	OID      string // headRefOid, the 40-char commit id
	RepoSlug string // headRepository.FullName ("owner/repo")
}

// GetPRHeadRef returns the head-ref details for a pull request. Used by
// `wgo to <PR URL>` to decide whether to fetch from origin or add a fork
// remote first.
func GetPRHeadRef(slug string, number int) (*PRHeadInfo, error) {
	c := defaultClient()
	pr, err := c.fetchPR(slug, number)
	if err != nil {
		return nil, fmt.Errorf("get PR #%d head ref: %w", number, err)
	}
	if pr.Head.Ref == "" {
		return nil, fmt.Errorf("github returned empty head ref for PR #%d", number)
	}
	return &PRHeadInfo{
		Ref:      pr.Head.Ref,
		BaseRef:  pr.Base.Ref,
		OID:      pr.Head.SHA,
		RepoSlug: pr.Head.Repo.FullName,
	}, nil
}

// IssueTitle returns the title of a GitHub issue.
func IssueTitle(owner, repo string, number int) (string, error) {
	c := defaultClient()
	endpoint := fmt.Sprintf("/repos/%s/%s/issues/%d", owner, repo, number)
	var issue struct {
		Title string `json:"title"`
	}
	if err := c.getJSON(endpoint, &issue); err != nil {
		return "", fmt.Errorf("get issue #%d title: %w", number, err)
	}
	title := strings.TrimSpace(issue.Title)
	if title == "" {
		return "", fmt.Errorf("github returned empty title for issue #%d", number)
	}
	return title, nil
}

// IssueBranchName creates a branch name from an issue number and title.
func IssueBranchName(number int, title string) string {
	slug := slugify(title)
	return fmt.Sprintf("%d-%s", number, slug)
}

// SanitizeBranch converts a branch name into a filesystem-safe path component.
func SanitizeBranch(branch string) string {
	s := branch
	s = strings.ReplaceAll(s, "/", "-")
	re := regexp.MustCompile(`[^a-zA-Z0-9\-_.]`)
	s = re.ReplaceAllString(s, "-")
	re = regexp.MustCompile(`-{2,}`)
	s = re.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 60 {
		s = s[:60]
		s = strings.TrimRight(s, "-")
	}
	return s
}

// PinBookmarkPrefix begins every name PinBookmark produces. A name is reserved
// only if it has the full `pr-<N>-` shape; see IsPinBookmark.
const PinBookmarkPrefix = "pr-"

// PinBookmark names the wgo-owned local bookmark that pins PR n's head when the
// head ref itself cannot be tracked. The PR number keeps it unique per repo
// even when SanitizeBranch collapses two long head refs to the same slug.
func PinBookmark(n int, branch string) string {
	return fmt.Sprintf("%s%d-%s", PinBookmarkPrefix, n, SanitizeBranch(branch))
}

// IsPinBookmark reports whether name is in the reserved namespace — the shape
// PinBookmark produces, `pr-<decimal>-<anything>`. The digits and the second
// separator are both required so that ordinary branches which merely start with
// "pr-" (pr-review-fixes) or happen to end there (pr-123) stay the user's own.
func IsPinBookmark(name string) bool {
	rest, ok := strings.CutPrefix(name, PinBookmarkPrefix)
	if !ok {
		return false
	}
	digits, _, ok := strings.Cut(rest, "-")
	if !ok || digits == "" {
		return false
	}
	return !strings.ContainsFunc(digits, func(r rune) bool { return r < '0' || r > '9' })
}

func slugify(s string) string {
	s = strings.ToLower(s)
	re := regexp.MustCompile(`[^a-z0-9]+`)
	s = re.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 50 {
		s = s[:50]
		s = strings.TrimRight(s, "-")
	}
	return s
}

// RepoCloneURL returns the HTTPS clone URL for a GitHub repo.
func RepoCloneURL(owner, repo string) string {
	return fmt.Sprintf("https://github.com/%s/%s.git", owner, repo)
}

// RepoDefaultBranch returns the default branch of a GitHub repo.
func RepoDefaultBranch(owner, repo string) (string, error) {
	c := defaultClient()
	endpoint := fmt.Sprintf("/repos/%s/%s", owner, repo)
	var rep struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.getJSON(endpoint, &rep); err != nil {
		return "", fmt.Errorf("get default branch for %s/%s: %w", owner, repo, err)
	}
	branch := strings.TrimSpace(rep.DefaultBranch)
	if branch == "" {
		return "", fmt.Errorf("empty default_branch from GitHub API for %s/%s", owner, repo)
	}
	return branch, nil
}

// PRMergeCommit holds the OID of the commit that landed the PR on the target branch.
type PRMergeCommit struct {
	OID string `json:"oid"`
}

// PRInfo contains information about a pull request.
type PRInfo struct {
	Number      int            `json:"number"`
	State       string         `json:"state"`
	Branch      string         `json:"headRefName"`
	BaseRefName string         `json:"baseRefName"`
	HeadSHA     string         `json:"headRefOid"`
	MergeCommit *PRMergeCommit `json:"mergeCommit"`
	MergedAt    *time.Time     `json:"mergedAt"`
	ClosedAt    *time.Time     `json:"closedAt"`
	URL         string         `json:"url"`
	Title       string         `json:"title"`
	Author      string         `json:"author"`
	// HeadRepoSlug is the "owner/repo" of the PR's head repository. It differs
	// from the base repo for fork PRs and is empty when GitHub omits the head
	// repo (e.g. a deleted fork). Used to fetch fork head branches on checkout.
	HeadRepoSlug string `json:"headRepoSlug"`
	// ReviewDecision is APPROVED, CHANGES_REQUESTED, or "" (see models.PRRef).
	// Populated only by ListPRsForBranchEnriched.
	ReviewDecision string `json:"reviewDecision"`
	// IsDraft reports whether the PR is a draft. Set on the base list path.
	IsDraft bool `json:"isDraft"`
	// Checks is the CI rollup for HeadSHA. Populated only by ListPRsForBranchEnriched.
	Checks models.CIStatus `json:"checks"`
	// UpdatedAt is when GitHub last updated the PR.
	UpdatedAt time.Time `json:"updatedAt"`
	// RequestedReviewers are pending review requests: user logins and
	// "team:<slug>" for teams. Set on the REST paths.
	RequestedReviewers []string `json:"requestedReviewers"`
}

// IsMerged reports whether the PR was merged.
func (p *PRInfo) IsMerged() bool {
	return strings.EqualFold(p.State, "merged") || p.MergedAt != nil
}

// IsClosed reports whether the PR was closed without merging.
func (p *PRInfo) IsClosed() bool {
	return strings.EqualFold(p.State, "closed") && !p.IsMerged()
}

// Client is the interface for GitHub operations.
type Client interface {
	GetPRStatus(repoPath, branch string) (*PRInfo, error)
	ListPRsForBranch(repoPath, branch string) ([]PRInfo, error)
	ClosePR(repoPath string, prNumber int) error
	DeleteRemoteBranch(repoPath, branch string) error
	Available() bool
	// GetPRBody fetches the current markdown body of a pull request.
	GetPRBody(repoPath string, prNumber int) (string, error)
	// UpdatePRBody overwrites the PR's body with the given markdown.
	UpdatePRBody(repoPath string, prNumber int, body string) error
	// UpdatePRBase retargets the PR's base branch (e.g. when a parent has merged).
	UpdatePRBase(repoPath string, prNumber int, baseBranch string) error
	// CreatePR opens a pull request and returns the created PR.
	CreatePR(repoPath string, opts CreatePROpts) (PRInfo, error)
	// AddLabels adds labels to an existing pull request.
	AddLabels(repoPath string, prNumber int, labels []string) error
	// ListPRsByBase returns open PRs whose base branch matches (stack children).
	ListPRsByBase(repoPath, base string) ([]PRInfo, error)
}

// CreatePROpts describes a pull request to open via CreatePR.
type CreatePROpts struct {
	Title string // PR title
	Head  string // head bookmark; for cross-fork PRs use "owner:branch"
	Base  string // base branch (parent bookmark or default branch)
	Body  string // PR body markdown
	Draft bool   // open as a draft
}

// CLIClient is the canonical GitHub Client implementation. The historical
// name is preserved so callers don't need to change; the implementation now
// talks to https://api.github.com directly rather than shelling out to gh.
type CLIClient struct {
	baseURL string
	http    *http.Client
	tokens  *tokenSource
	tr      *transport

	// slugResolver lets tests inject a fake repo-path -> "owner/repo" lookup.
	// In production we shell out to `jj git remote list -R <path>`.
	slugResolver func(repoPath string) (string, error)

	// headOwnerResolver returns the GitHub owners whose repos carry branch,
	// beyond the base repo's own owner. A PR opened from a fork lists its head
	// as "fork-owner:branch", so a lookup that only asks under the base owner
	// never finds it. In production this reads the remotes jj records for the
	// bookmark; tests inject a fixed answer.
	headOwnerResolver func(repoPath, branch string) []string

	// retryBackoff is the wait before each retry of a GraphQL page that
	// failed transiently (see Transient); its length is the retry count.
	retryBackoff []time.Duration

	// ctx, when set (WithContext), is the context of the REST requests
	// that take none of their own.
	ctx context.Context
}

// WithContext returns a copy of c whose REST requests are abandoned when ctx
// is done. The copy shares c's credentials, cache and transport.
func (c *CLIClient) WithContext(ctx context.Context) *CLIClient {
	cc := *c
	cc.ctx = ctx
	return &cc
}

// reqContext is the context of a request that takes none: WithContext's, else
// the background.
func (c *CLIClient) reqContext() context.Context {
	if c.ctx != nil {
		return c.ctx
	}
	return context.Background()
}

// ClientOption configures a CLIClient at construction time.
type ClientOption func(*CLIClient)

// WithBaseURL overrides the API base URL. Useful in tests and for GHE.
func WithBaseURL(u string) ClientOption {
	return func(c *CLIClient) { c.baseURL = strings.TrimRight(u, "/") }
}

// WithHTTPClient injects a custom *http.Client (e.g. with a test transport).
func WithHTTPClient(h *http.Client) ClientOption {
	return func(c *CLIClient) { c.http = h }
}

// WithSlugResolver lets callers/tests inject a custom repo-path -> slug
// resolver. The default uses `jj git remote list` to derive the slug.
func WithSlugResolver(fn func(repoPath string) (string, error)) ClientOption {
	return func(c *CLIClient) { c.slugResolver = fn }
}

// WithHeadOwnerResolver lets tests inject the repo-path + branch -> fork
// owners lookup used to find PRs opened from forks.
func WithHeadOwnerResolver(fn func(repoPath, branch string) []string) ClientOption {
	return func(c *CLIClient) { c.headOwnerResolver = fn }
}

// WithToken sets a fixed API token, bypassing GITHUB_TOKEN/gh resolution.
// Primarily for tests.
func WithToken(tok string) ClientOption {
	return func(c *CLIClient) {
		c.tokens = &tokenSource{}
		c.tokens.SetToken(tok)
	}
}

// WithRetryBackoff sets the waits before each retry of a GraphQL page that
// failed transiently (see Transient): 1s, 2s and 4s by default. The number
// of waits is the number of retries. Tests pass zeros.
func WithRetryBackoff(waits ...time.Duration) ClientOption {
	return func(c *CLIClient) { c.retryBackoff = append([]time.Duration{}, waits...) }
}

const (
	defaultBaseURL  = "https://api.github.com"
	defaultCacheTTL = 60 * time.Second
)

// NewClient creates a new GitHub API client.
func NewClient(opts ...ClientOption) *CLIClient {
	c := &CLIClient{
		baseURL: defaultBaseURL,
		tokens:  &tokenSource{},
	}
	c.slugResolver = c.defaultSlugResolver
	c.headOwnerResolver = defaultHeadOwnerResolver
	c.retryBackoff = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	for _, opt := range opts {
		opt(c)
	}
	if c.http == nil {
		c.tr = newTransport(http.DefaultTransport, c.tokens, defaultCacheTTL)
		c.http = &http.Client{
			Timeout:   30 * time.Second,
			Transport: c.tr,
		}
	} else if c.tr == nil {
		// If a caller injected a *http.Client, leave its transport alone;
		// it's their responsibility to wire auth/cache as needed.
		c.tr = newTransport(http.DefaultTransport, c.tokens, defaultCacheTTL)
	}
	return c
}

// defaultClient is used by package-level functions (PRBranch, IssueTitle,
// RepoDefaultBranch). It memoizes a single client across calls so that
// caching/auth state is shared.
var (
	defaultClientMu       sync.Mutex
	defaultClientInstance *CLIClient
)

// defaultClient creates the shared client on first use. Callers may run
// concurrently (wgo clean scans repos in parallel), so creation is locked.
func defaultClient() *CLIClient {
	defaultClientMu.Lock()
	defer defaultClientMu.Unlock()
	if defaultClientInstance == nil {
		defaultClientInstance = NewClient()
	}
	return defaultClientInstance
}

// Available reports whether the client can make authenticated requests.
// We retain the historical name so callers don't change. The semantics are
// the same as before: returns false if we can't reach GitHub at all.
//
// Implementation: returns true if a token can be resolved, or if gh is on
// PATH (so a token lookup would succeed). We avoid making an HTTP call on
// the hot path.
func (c *CLIClient) Available() bool {
	if tok, err := c.tokens.Token(); err == nil && tok != "" {
		return true
	}
	return ghAvailable()
}

// GetPRByNumber fetches PR details by number, resolving the repo slug
// from repoPath's "origin" remote. Used by `wgo pr --open N` to translate
// a PR number into a browser URL without shelling out to `gh`.
func (c *CLIClient) GetPRByNumber(repoPath string, number int) (*PRInfo, error) {
	slug, err := c.resolveSlug(repoPath)
	if err != nil {
		return nil, err
	}
	pr, err := c.fetchPR(slug, number)
	if err != nil {
		return nil, err
	}
	return pr.toPRInfo(), nil
}

// PRCommit is one commit on a pull request's head branch.
type PRCommit struct {
	SHA         string    // full commit id
	CommittedAt time.Time // committer date
}

// ListPRCommits returns the commits of PR number in branch order, oldest
// first. GitHub reports at most 250; a longer PR is truncated there. The list
// of a merged PR never changes, so callers may cache it indefinitely.
func (c *CLIClient) ListPRCommits(repoPath string, number int) ([]PRCommit, error) {
	slug, err := c.resolveSlug(repoPath)
	if err != nil {
		return nil, err
	}
	var out []PRCommit
	for page := 1; page <= 3; page++ {
		var batch []struct {
			SHA    string `json:"sha"`
			Commit struct {
				Committer struct {
					Date time.Time `json:"date"`
				} `json:"committer"`
			} `json:"commit"`
		}
		endpoint := fmt.Sprintf("/repos/%s/pulls/%d/commits?per_page=100&page=%d", slug, number, page)
		if err := c.getJSON(endpoint, &batch); err != nil {
			return nil, fmt.Errorf("list commits of PR #%d: %w", number, err)
		}
		for _, b := range batch {
			out = append(out, PRCommit{SHA: b.SHA, CommittedAt: b.Commit.Committer.Date})
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

// GetPRStatus fetches PR status for a branch. Returns (nil, nil) if no PR
// exists, mirroring the previous behavior. Authentication failures and
// transport errors are also collapsed to (nil, nil) for graceful degradation
// in the dashboard codepaths.
func (c *CLIClient) GetPRStatus(repoPath, branch string) (*PRInfo, error) {
	if !c.Available() {
		return nil, nil
	}
	slug, err := c.resolveSlug(repoPath)
	if err != nil || slug == "" {
		return nil, nil
	}
	list, err := c.listPRsForHead(repoPath, slug, branch, "open", 1)
	if err != nil || len(list) == 0 {
		return nil, nil
	}
	return list[0].toPRInfo(), nil
}

// listPRsForHead lists PRs against slug whose head is branch, in any of the
// repos that carry it: the base repo itself, plus every fork owner the
// headOwnerResolver reports. Results are concatenated in that order, each
// owner's query capped at perPage. Any failed query fails the whole call so
// a partial answer is never cached as authoritative.
func (c *CLIClient) listPRsForHead(repoPath, slug, branch, state string, perPage int) ([]apiPullRequest, error) {
	baseOwner, _ := splitOwnerRepo(slug)
	owners := []string{baseOwner}
	if c.headOwnerResolver != nil {
		for _, o := range c.headOwnerResolver(repoPath, branch) {
			if o != "" && !slices.ContainsFunc(owners, func(s string) bool { return strings.EqualFold(s, o) }) {
				owners = append(owners, o)
			}
		}
	}
	var out []apiPullRequest
	for _, owner := range owners {
		endpoint := fmt.Sprintf("/repos/%s/pulls?head=%s:%s&state=%s&per_page=%d",
			slug, owner, url.QueryEscape(branch), state, perPage)
		var list []apiPullRequest
		if err := c.getJSON(endpoint, &list); err != nil {
			return nil, err
		}
		out = append(out, list...)
	}
	return out, nil
}

// defaultHeadOwnerResolver reports the GitHub owners of the remotes jj has
// recorded the bookmark on — e.g. the "pr-4060-fork" remote `wto` adds for a
// fork PR. It is a best-effort read: any failure yields no extra owners.
func defaultHeadOwnerResolver(repoPath, branch string) []string {
	// --ignore-working-copy: a PR lookup must not snapshot the workspace.
	jjc := &jj.CLIClient{Binary: "jj", IgnoreWorkingCopy: true}
	urls, err := jjc.BookmarkRemoteURLs(repoPath, branch)
	if err != nil {
		return nil
	}
	var owners []string
	for _, u := range urls {
		if owner, _ := splitOwnerRepo(SlugFromRemoteURL(u)); owner != "" {
			owners = append(owners, owner)
		}
	}
	return owners
}

// CreatePR opens a pull request via POST /repos/{slug}/pulls and returns the
// created PR. Unlike the read paths, this is a write, so it returns an error
// (rather than degrading to a zero value) when no token is available.
func (c *CLIClient) CreatePR(repoPath string, opts CreatePROpts) (PRInfo, error) {
	if !c.Available() {
		return PRInfo{}, fmt.Errorf("github: no token available to create PR")
	}
	if opts.Head == "" || opts.Base == "" {
		return PRInfo{}, fmt.Errorf("github: create PR requires head and base")
	}
	slug, err := c.resolveSlug(repoPath)
	if err != nil {
		return PRInfo{}, err
	}
	endpoint := fmt.Sprintf("/repos/%s/pulls", slug)
	payload := map[string]any{
		"title": opts.Title,
		"head":  opts.Head,
		"base":  opts.Base,
		"body":  opts.Body,
		"draft": opts.Draft,
	}
	var pr apiPullRequest
	if err := c.bodyJSON(http.MethodPost, endpoint, payload, &pr); err != nil {
		return PRInfo{}, fmt.Errorf("create PR: %w", err)
	}
	return *pr.toPRInfo(), nil
}

// AddLabels adds labels to a PR. GitHub's create-PR endpoint does not accept
// labels, so this is a second call against the issues API (a PR is an issue).
// Labels that do not exist in the repo are created by GitHub with a default
// colour. Adding a label the PR already carries is a no-op.
func (c *CLIClient) AddLabels(repoPath string, prNumber int, labels []string) error {
	if len(labels) == 0 {
		return nil
	}
	if !c.Available() {
		return fmt.Errorf("github: no token available to label PR")
	}
	slug, err := c.resolveSlug(repoPath)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("/repos/%s/issues/%d/labels", slug, prNumber)
	payload := map[string]any{"labels": labels}
	var out []struct {
		Name string `json:"name"`
	}
	if err := c.bodyJSON(http.MethodPost, endpoint, payload, &out); err != nil {
		return fmt.Errorf("add labels: %w", err)
	}
	return nil
}

// ListPRsByBase returns open PRs whose base branch matches. Used by stack
// enumeration to find a node's children. Returns (nil, nil) on any error for
// graceful degradation, mirroring ListPRsForBranch.
func (c *CLIClient) ListPRsByBase(repoPath, base string) ([]PRInfo, error) {
	if !c.Available() {
		return nil, nil
	}
	slug, err := c.resolveSlug(repoPath)
	if err != nil || slug == "" {
		return nil, nil
	}
	endpoint := fmt.Sprintf("/repos/%s/pulls?base=%s&state=open&per_page=50",
		slug, url.QueryEscape(base))
	var list []apiPullRequest
	if err := c.getJSON(endpoint, &list); err != nil {
		return nil, nil
	}
	out := make([]PRInfo, 0, len(list))
	for i := range list {
		out = append(out, *list[i].toPRInfo())
	}
	return out, nil
}

// ErrNoAuth is returned when no GitHub credentials can be resolved at all:
// no GITHUB_TOKEN and no gh CLI to fall back on.
var ErrNoAuth = errors.New("no GitHub credentials: set GITHUB_TOKEN or run `gh auth login`")

// ListPRsForBranch returns all PRs (any state) whose head branch matches,
// including PRs opened from forks the bookmark has been fetched from.
//
// Every failure mode is reported as an error rather than an empty list. The
// distinction matters because the caller caches the result: an empty list is
// recorded as the authoritative "this branch has no PRs", so laundering a rate
// limit or an expired token into one pins that answer onto a branch that
// actually has an open PR (WGO-137).
func (c *CLIClient) ListPRsForBranch(repoPath, branch string) ([]PRInfo, error) {
	if !c.Available() {
		return nil, ErrNoAuth
	}
	slug, err := c.resolveSlug(repoPath)
	if err != nil {
		return nil, err
	}
	if slug == "" {
		return nil, fmt.Errorf("could not determine GitHub repo slug for %s", repoPath)
	}
	list, err := c.listPRsForHead(repoPath, slug, branch, "all", 5)
	if err != nil {
		return nil, err
	}
	out := make([]PRInfo, 0, len(list))
	for i := range list {
		out = append(out, *list[i].toPRInfo())
	}
	return out, nil
}

// ListPRsForBranchEnriched is ListPRsForBranch plus the per-PR review decision
// and CI rollup. It issues extra API calls (reviews + checks per PR), so it is
// used only by the PR cache fetcher off the statusline hot path; the enriched
// fields then round-trip through the cache. Enrichment degrades gracefully:
// any per-PR fetch error leaves that field empty rather than failing the call.
func (c *CLIClient) ListPRsForBranchEnriched(repoPath, branch string) ([]PRInfo, error) {
	prs, err := c.ListPRsForBranch(repoPath, branch)
	if err != nil || len(prs) == 0 {
		return prs, err
	}
	slug, err := c.resolveSlug(repoPath)
	if err != nil || slug == "" {
		return prs, nil
	}
	var wg sync.WaitGroup
	for i := range prs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			pr := &prs[i]
			pr.ReviewDecision = c.fetchReviewDecision(slug, pr.Number)
			checks, failingURL := c.fetchCIStatus(slug, pr.HeadSHA)
			checks.URL = ciDeepLink(pr.URL, pr.Number, pr.BaseRefName, checks.State, failingURL)
			pr.Checks = checks
		}(i)
	}
	wg.Wait()
	return prs, nil
}

// ClosePR closes a pull request.
func (c *CLIClient) ClosePR(repoPath string, prNumber int) error {
	slug, err := c.resolveSlug(repoPath)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("/repos/%s/pulls/%d", slug, prNumber)
	return c.patchJSON(endpoint, map[string]string{"state": "closed"}, nil)
}

// DeleteRemoteBranch deletes a remote branch via the GitHub Git Data API.
func (c *CLIClient) DeleteRemoteBranch(repoPath, branch string) error {
	slug, err := c.resolveSlug(repoPath)
	if err != nil {
		return err
	}
	// GitHub requires the ref path to be url-escaped per segment; branch
	// names with slashes need percent-escaping rather than path-joining.
	endpoint := fmt.Sprintf("/repos/%s/git/refs/heads/%s", slug, url.PathEscape(branch))
	resp, err := c.doRaw(http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusNoContent, http.StatusOK:
		return nil
	case http.StatusUnprocessableEntity, http.StatusNotFound:
		// 422 with "Reference does not exist" — already deleted; treat as success.
		body, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(body), "Reference does not exist") || resp.StatusCode == http.StatusNotFound {
			return nil
		}
		return apiErrorFromResp(http.MethodDelete, endpoint, resp.StatusCode, body)
	default:
		body, _ := io.ReadAll(resp.Body)
		return apiErrorFromResp(http.MethodDelete, endpoint, resp.StatusCode, body)
	}
}

// GetPRBody fetches the current markdown body of a pull request.
func (c *CLIClient) GetPRBody(repoPath string, prNumber int) (string, error) {
	slug, err := c.resolveSlug(repoPath)
	if err != nil {
		return "", err
	}
	pr, err := c.fetchPR(slug, prNumber)
	if err != nil {
		return "", fmt.Errorf("get PR #%d body: %w", prNumber, err)
	}
	return pr.Body, nil
}

// UpdatePRBody overwrites the PR's body with the given markdown.
func (c *CLIClient) UpdatePRBody(repoPath string, prNumber int, body string) error {
	slug, err := c.resolveSlug(repoPath)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("/repos/%s/pulls/%d", slug, prNumber)
	return c.patchJSON(endpoint, map[string]string{"body": body}, nil)
}

// UpdatePRBase retargets the PR's base branch.
func (c *CLIClient) UpdatePRBase(repoPath string, prNumber int, baseBranch string) error {
	if baseBranch == "" {
		return fmt.Errorf("base branch is required")
	}
	slug, err := c.resolveSlug(repoPath)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("/repos/%s/pulls/%d", slug, prNumber)
	return c.patchJSON(endpoint, map[string]string{"base": baseBranch}, nil)
}

// fetchPR loads a single PR by number.
func (c *CLIClient) fetchPR(slug string, number int) (*apiPullRequest, error) {
	endpoint := fmt.Sprintf("/repos/%s/pulls/%d", slug, number)
	var pr apiPullRequest
	if err := c.getJSON(endpoint, &pr); err != nil {
		return nil, err
	}
	return &pr, nil
}

// resolveSlug derives "owner/repo" from a workspace path. The github package
// stays decoupled from internal/jj by shelling out to `jj git remote list`
// directly; tests can override via WithSlugResolver.
func (c *CLIClient) resolveSlug(repoPath string) (string, error) {
	if c.slugResolver != nil {
		return c.slugResolver(repoPath)
	}
	return c.defaultSlugResolver(repoPath)
}

// defaultSlugResolver tries, in order:
//  1. `jj git remote list -R <path>` for pure jj repos
//  2. reading .git/config for git-only (or colocated) repos
//
// Returns the first valid GitHub origin slug.
func (c *CLIClient) defaultSlugResolver(repoPath string) (string, error) {
	// Try jj first (this is the primary backend going forward).
	if out, err := exec.Command("jj", "git", "remote", "list", "-R", repoPath).Output(); err == nil {
		if slug := parseGitHubSlugFromRemoteList(string(out)); slug != "" {
			return slug, nil
		}
	}
	// Fall back to reading .git/config so callers in legacy/colocated repos
	// continue to work without requiring jj on PATH.
	if slug := readSlugFromGitConfig(repoPath); slug != "" {
		return slug, nil
	}
	return "", fmt.Errorf("could not determine GitHub repo slug for %s", repoPath)
}

// parseGitHubSlugFromRemoteList parses "<remote> <url>" lines, preferring
// the "origin" remote, and returns owner/repo if the URL points at GitHub.
func parseGitHubSlugFromRemoteList(out string) string {
	var originURL, anyURL string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}
		remote, urlStr := parts[0], parts[1]
		if remote == "origin" {
			originURL = urlStr
		} else if anyURL == "" {
			anyURL = urlStr
		}
	}
	for _, u := range []string{originURL, anyURL} {
		if u == "" {
			continue
		}
		if slug := SlugFromRemoteURL(u); slug != "" {
			return slug
		}
	}
	return ""
}

// SlugFromRemoteURL parses common git remote URL shapes (https, ssh, scp-style)
// and returns owner/repo if the host is github.com. Returns "" on no match.
func SlugFromRemoteURL(remote string) string {
	remote = strings.TrimSpace(remote)
	if remote == "" {
		return ""
	}
	// scp-style: git@github.com:owner/repo.git
	if strings.HasPrefix(remote, "git@") {
		rest := strings.TrimPrefix(remote, "git@")
		idx := strings.Index(rest, ":")
		if idx < 0 {
			return ""
		}
		host := rest[:idx]
		path := strings.TrimPrefix(rest[idx+1:], "/")
		path = strings.TrimSuffix(path, ".git")
		if !strings.EqualFold(host, "github.com") {
			return ""
		}
		return path
	}
	// URL form
	u, err := url.Parse(remote)
	if err != nil {
		return ""
	}
	if !strings.EqualFold(u.Host, "github.com") && !strings.EqualFold(u.Host, "www.github.com") {
		return ""
	}
	path := strings.Trim(u.Path, "/")
	path = strings.TrimSuffix(path, ".git")
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

// readSlugFromGitConfig parses .git/config for a github.com origin URL.
// Returns "" on any failure or if no GitHub remote is found.
func readSlugFromGitConfig(repoPath string) string {
	candidates := []string{
		filepath.Join(repoPath, ".git", "config"),
		filepath.Join(repoPath, ".git"), // worktree case (.git is a file)
	}
	for _, p := range candidates {
		data, err := readGitConfig(p)
		if err != nil || data == "" {
			continue
		}
		if slug := slugFromGitConfigContent(data); slug != "" {
			return slug
		}
	}
	return ""
}

// slugFromGitConfigContent scans an INI-style .git/config content for
// [remote "origin"] (and any remote) url= and returns a GitHub slug.
func slugFromGitConfigContent(content string) string {
	var current string
	type remote struct{ url string }
	remotes := map[string]*remote{}
	scanner := strings.Split(content, "\n")
	for _, ln := range scanner {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "[remote ") {
			// e.g. [remote "origin"]
			start := strings.Index(ln, `"`)
			end := strings.LastIndex(ln, `"`)
			if start >= 0 && end > start {
				current = ln[start+1 : end]
				remotes[current] = &remote{}
			} else {
				current = ""
			}
			continue
		}
		if strings.HasPrefix(ln, "[") {
			current = ""
			continue
		}
		if current == "" {
			continue
		}
		if !strings.HasPrefix(ln, "url") {
			continue
		}
		_, value, ok := strings.Cut(ln, "=")
		if !ok {
			continue
		}
		remotes[current].url = strings.TrimSpace(value)
	}
	for _, name := range []string{"origin"} {
		if r, ok := remotes[name]; ok {
			if slug := SlugFromRemoteURL(r.url); slug != "" {
				return slug
			}
		}
	}
	for _, r := range remotes {
		if slug := SlugFromRemoteURL(r.url); slug != "" {
			return slug
		}
	}
	return ""
}

// readGitConfig handles both the directory case (.git/config exists) and the
// worktree case (.git is a file with "gitdir: <path>").
func readGitConfig(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		data, err := os.ReadFile(filepath.Join(path, "config"))
		return string(data), err
	}
	if strings.HasSuffix(path, "config") {
		data, err := os.ReadFile(path)
		return string(data), err
	}
	// .git file: "gitdir: <path>"
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for _, ln := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(ln, "gitdir:") {
			gitdir := strings.TrimSpace(strings.TrimPrefix(ln, "gitdir:"))
			// gitdir may be a path to a worktree's .git directory (commondir's
			// config is elsewhere). For our purposes, try the same directory
			// first and bubble up to commondir.
			candidates := []string{
				filepath.Join(gitdir, "config"),
				filepath.Join(gitdir, "..", "..", "config"),
			}
			for _, c := range candidates {
				if d, err := os.ReadFile(c); err == nil {
					return string(d), nil
				}
			}
		}
	}
	return "", nil
}

// --- HTTP helpers ---

// GetJSONContext performs an authenticated GET to endpoint (a leading-"/" path
// relative to the API base URL) and unmarshals the JSON response into v.
func (c *CLIClient) GetJSONContext(ctx context.Context, endpoint string, v any) error {
	return c.getJSONContext(ctx, endpoint, v)
}

// GetPaginatedJSONContext performs an authenticated GET to a JSON-array
// endpoint, following GitHub's Link rel="next" headers until exhausted, and
// returns all decoded elements across pages.
func (c *CLIClient) GetPaginatedJSONContext(ctx context.Context, endpoint string) ([]json.RawMessage, error) {
	baseParsed, err := url.Parse(c.baseURL)
	if err != nil {
		return nil, fmt.Errorf("github api: parse base URL: %w", err)
	}
	var all []json.RawMessage
	next := endpoint
	seen := map[string]bool{}
	for next != "" {
		if seen[next] {
			return nil, fmt.Errorf("github api: pagination loop at %s", next)
		}
		seen[next] = true

		resp, err := c.doRawContext(ctx, http.MethodGet, next, nil)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("github api: reading body: %w", readErr)
		}
		if resp.StatusCode >= 400 {
			return nil, apiErrorFromResp(http.MethodGet, next, resp.StatusCode, body)
		}
		var page []json.RawMessage
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("github api: parse paginated response from %s: %w", next, err)
		}
		all = append(all, page...)

		link := nextLinkURL(resp.Header.Get("Link"))
		if link == "" {
			break
		}
		parsed, err := url.Parse(link)
		if err != nil || parsed.Host != baseParsed.Host {
			return nil, fmt.Errorf("github api: refusing cross-host pagination link %q", link)
		}
		next = link
	}
	return all, nil
}

// nextLinkURL extracts the URL for rel="next" from an RFC 5988 Link header.
func nextLinkURL(header string) string {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if !strings.Contains(part, `rel="next"`) {
			continue
		}
		start := strings.IndexByte(part, '<')
		end := strings.IndexByte(part, '>')
		if start >= 0 && end > start+1 {
			return part[start+1 : end]
		}
	}
	return ""
}

// getJSON performs a GET and unmarshals the JSON body into v.
func (c *CLIClient) getJSON(endpoint string, v any) error {
	return c.getJSONContext(c.reqContext(), endpoint, v)
}

// getJSONContext is getJSON, abandoned when ctx is done.
func (c *CLIClient) getJSONContext(ctx context.Context, endpoint string, v any) error {
	resp, err := c.doRawContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("github api: reading body: %w", err)
	}
	if resp.StatusCode >= 400 {
		return apiErrorFromResp(http.MethodGet, endpoint, resp.StatusCode, body)
	}
	if v == nil {
		return nil
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("github api: parse response from %s: %w", endpoint, err)
	}
	return nil
}

// patchJSON performs a PATCH with body and (if v != nil) unmarshals the response.
func (c *CLIClient) patchJSON(endpoint string, body any, v any) error {
	return c.bodyJSON(http.MethodPatch, endpoint, body, v)
}

// postJSON performs a POST with body and (if v != nil) unmarshals the response.
func (c *CLIClient) bodyJSON(method, endpoint string, body, v any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("github api: marshal request body: %w", err)
		}
		rdr = bytes.NewReader(b)
	}
	resp, err := c.doRaw(method, endpoint, rdr)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("github api: reading body: %w", err)
	}
	if resp.StatusCode >= 400 {
		return apiErrorFromResp(method, endpoint, resp.StatusCode, respBody)
	}
	if v == nil {
		return nil
	}
	if len(respBody) == 0 {
		return nil
	}
	if err := json.Unmarshal(respBody, v); err != nil {
		return fmt.Errorf("github api: parse response from %s: %w", endpoint, err)
	}
	return nil
}

// doRaw performs the HTTP request and returns the raw response. The caller is
// responsible for closing the body.
func (c *CLIClient) doRaw(method, endpoint string, body io.Reader) (*http.Response, error) {
	return c.doRawContext(c.reqContext(), method, endpoint, body)
}

// doRawContext is doRaw, abandoned when ctx is done.
func (c *CLIClient) doRawContext(ctx context.Context, method, endpoint string, body io.Reader) (*http.Response, error) {
	u, err := c.absURL(endpoint)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, fmt.Errorf("github api: build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.http.Do(req)
}

func (c *CLIClient) absURL(endpoint string) (string, error) {
	if strings.HasPrefix(endpoint, "http://") || strings.HasPrefix(endpoint, "https://") {
		return endpoint, nil
	}
	if !strings.HasPrefix(endpoint, "/") {
		return "", fmt.Errorf("github api: endpoint must start with '/': %q", endpoint)
	}
	return c.baseURL + endpoint, nil
}

// apiErrorFromResp builds a typed APIError, including a rate-limit decode
// when GitHub returns 403 with X-RateLimit-Remaining=0 in the body's message.
func apiErrorFromResp(method, endpoint string, status int, body []byte) error {
	if status == http.StatusForbidden || status == http.StatusTooManyRequests {
		if strings.Contains(string(body), "API rate limit exceeded") ||
			strings.Contains(string(body), "rate limit") {
			return &RateLimitError{Message: string(body)}
		}
	}
	return &APIError{
		StatusCode: status,
		URL:        endpoint,
		Body:       string(body),
		Method:     method,
	}
}

// --- base64 contents helper (used by GetSpecFrontmatterForBranch) ---

func decodeBase64Content(s string) ([]byte, error) {
	// GitHub returns base64 with embedded newlines.
	clean := strings.ReplaceAll(s, "\n", "")
	clean = strings.TrimSpace(clean)
	return base64.StdEncoding.DecodeString(clean)
}
