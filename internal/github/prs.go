package github

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/dmihalcik-virtru/wgo/models"
)

func splitOwnerRepo(slug string) (owner, repo string) {
	parts := strings.SplitN(slug, "/", 2)
	if len(parts) == 2 {
		return parts[0], parts[1]
	}
	return slug, ""
}

// CurrentUser returns the authenticated GitHub username.
func (c *CLIClient) CurrentUser() (string, error) {
	var u apiUserInfo
	if err := c.getJSON("/user", &u); err != nil {
		return "", fmt.Errorf("get authenticated user: %w", err)
	}
	if u.Login == "" {
		return "", fmt.Errorf("github /user returned empty login")
	}
	return u.Login, nil
}

// fetchCIStatus fetches the check-runs and legacy commit statuses for a head
// SHA and rolls them up into a CIStatus. It returns the zero (State "none")
// status when sha is empty or both endpoints fail. The second return is the
// failing job's URL for deep-linking, or "" when nothing failed.
func (c *CLIClient) fetchCIStatus(slug, headSHA string) (models.CIStatus, string) {
	if headSHA == "" {
		return models.CIStatus{State: "none"}, ""
	}
	var runs apiCheckRunsResponse
	if err := c.getJSON(fmt.Sprintf("/repos/%s/commits/%s/check-runs", slug, headSHA), &runs); err != nil {
		runs = apiCheckRunsResponse{}
	}
	var combined apiCombinedStatus
	if err := c.getJSON(fmt.Sprintf("/repos/%s/commits/%s/status", slug, headSHA), &combined); err != nil {
		combined = apiCombinedStatus{}
	}
	return summarizeChecks(runs, combined)
}

// summarizeChecks rolls up check-runs and legacy commit statuses into a single
// CIStatus. Rollup precedence is failure > pending > success; State is "none"
// when there are no checks at all. The returned string is the html_url of the
// first failing check-run, or "" when nothing failed. Pure and table-tested.
func summarizeChecks(runs apiCheckRunsResponse, combined apiCombinedStatus) (models.CIStatus, string) {
	var st models.CIStatus
	var failingURL string
	for _, r := range runs.CheckRuns {
		switch {
		case !strings.EqualFold(r.Status, "completed"):
			st.Pending++
		case isFailureConclusion(r.Conclusion):
			st.Failed++
			if failingURL == "" {
				failingURL = r.HTMLURL
			}
		default: // success, neutral, skipped, stale, ...
			st.Passed++
		}
	}
	for _, s := range combined.Statuses {
		switch strings.ToLower(s.State) {
		case "failure", "error":
			st.Failed++
		case "pending":
			st.Pending++
		default: // success
			st.Passed++
		}
	}
	st.Total = st.Passed + st.Failed + st.Pending
	switch {
	case st.Total == 0:
		st.State = "none"
	case st.Failed > 0:
		st.State = "failure"
	case st.Pending > 0:
		st.State = "pending"
	default:
		st.State = "success"
	}
	return st, failingURL
}

// isFailureConclusion reports whether a completed check-run conclusion counts as
// a CI failure. Neutral/skipped/stale are treated as non-failing.
func isFailureConclusion(conclusion string) bool {
	switch strings.ToLower(conclusion) {
	case "failure", "timed_out", "cancelled", "action_required", "startup_failure":
		return true
	}
	return false
}

// ciDeepLink builds the per-state CI deep link from the PR's own html_url:
// failing job (failure, falling back to the checks tab), merge-queue view
// (pending), or the checks tab (success). Empty for state "none"/"".
func ciDeepLink(prURL string, number int, base, state, failingURL string) string {
	switch state {
	case "failure":
		if failingURL != "" {
			return failingURL
		}
		return prURL + "/checks"
	case "success":
		return prURL + "/checks"
	case "pending":
		repo := strings.TrimSuffix(prURL, fmt.Sprintf("/pull/%d", number))
		if repo == prURL || base == "" {
			return prURL + "/checks" // couldn't derive repo root / no base
		}
		return repo + "/queue/" + base
	default:
		return ""
	}
}

// fetchReviewDecision computes a rolled-up review decision from a PR's reviews:
// the latest non-comment review per user wins; any CHANGES_REQUESTED yields
// CHANGES_REQUESTED, else any APPROVED yields APPROVED, else "". REVIEW_REQUIRED
// is not synthesized (it needs branch-protection data). Returns "" on error.
func (c *CLIClient) fetchReviewDecision(slug string, number int) string {
	reviews, err := c.listReviewsForPR(slug, number)
	if err != nil {
		return ""
	}
	return rollupReviewDecision(reviews)
}

// rollupReviewDecision collapses reviews to the latest decisive state per user,
// then rolls them up. Pure and table-tested.
func rollupReviewDecision(reviews []apiReview) string {
	latest := make(map[string]apiReview)
	for _, r := range reviews {
		state := strings.ToUpper(r.State)
		// COMMENTED and PENDING are not decisions; they don't change a user's
		// standing verdict.
		if state == "COMMENTED" || state == "PENDING" {
			continue
		}
		prev, ok := latest[r.User.Login]
		if !ok || r.SubmittedAt.After(prev.SubmittedAt) {
			latest[r.User.Login] = r
		}
	}
	approved := false
	for _, r := range latest {
		switch strings.ToUpper(r.State) {
		case "CHANGES_REQUESTED":
			return "CHANGES_REQUESTED"
		case "APPROVED":
			approved = true
		}
		// DISMISSED counts as decisive-but-clears: it leaves no verdict.
	}
	if approved {
		return "APPROVED"
	}
	return ""
}

func (c *CLIClient) listReviewsForPR(slug string, number int) ([]apiReview, error) {
	endpoint := fmt.Sprintf("/repos/%s/pulls/%d/reviews?per_page=100", slug, number)
	var out []apiReview
	if err := c.getJSON(endpoint, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetSpecFrontmatterForBranch fetches a raw spec file from a remote branch
// via the GitHub Contents API and returns the YAML frontmatter block
// (between --- delimiters). Returns ("", nil) when the file does not exist
// on that branch.
func (c *CLIClient) GetSpecFrontmatterForBranch(slug, branch, specPath string) (string, error) {
	if !c.Available() {
		return "", nil
	}
	endpoint := fmt.Sprintf("/repos/%s/contents/%s?ref=%s",
		slug, specPath, url.QueryEscape(branch))
	var contents apiContents
	err := c.getJSON(endpoint, &contents)
	if err != nil {
		if IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("github contents %s: %w", endpoint, err)
	}
	if !strings.EqualFold(contents.Encoding, "base64") {
		return contents.Content, nil
	}
	decoded, err := decodeBase64Content(contents.Content)
	if err != nil {
		return "", nil
	}
	return string(decoded), nil
}
