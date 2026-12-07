package github

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseGitHubURL(t *testing.T) {
	tests := []struct {
		name      string
		url       string
		wantOwner string
		wantRepo  string
		wantType  URLType
		wantIdent string
		wantErr   bool
	}{
		{
			name:      "PR URL",
			url:       "https://github.com/virtru/wgo/pull/42",
			wantOwner: "virtru",
			wantRepo:  "wgo",
			wantType:  URLTypePR,
			wantIdent: "42",
		},
		{
			name:      "branch URL",
			url:       "https://github.com/virtru/wgo/tree/main",
			wantOwner: "virtru",
			wantRepo:  "wgo",
			wantType:  URLTypeBranch,
			wantIdent: "main",
		},
		{
			name:      "branch with slashes",
			url:       "https://github.com/virtru/wgo/tree/feature/auth/oauth",
			wantOwner: "virtru",
			wantRepo:  "wgo",
			wantType:  URLTypeBranch,
			wantIdent: "feature/auth/oauth",
		},
		{
			name:      "issue URL",
			url:       "https://github.com/virtru/wgo/issues/123",
			wantOwner: "virtru",
			wantRepo:  "wgo",
			wantType:  URLTypeIssue,
			wantIdent: "123",
		},
		{
			name:      "repo-only URL",
			url:       "https://github.com/virtru/wgo",
			wantOwner: "virtru",
			wantRepo:  "wgo",
			wantType:  URLTypeBranch,
			wantIdent: "",
		},
		{
			name:      "repo URL with .git suffix",
			url:       "https://github.com/virtru/wgo.git",
			wantOwner: "virtru",
			wantRepo:  "wgo",
			wantType:  URLTypeBranch,
			wantIdent: "",
		},
		{
			name:      "www.github.com",
			url:       "https://www.github.com/virtru/wgo/pull/1",
			wantOwner: "virtru",
			wantRepo:  "wgo",
			wantType:  URLTypePR,
			wantIdent: "1",
		},
		{name: "not GitHub", url: "https://gitlab.com/virtru/wgo", wantErr: true},
		{name: "missing repo", url: "https://github.com/virtru", wantErr: true},
		{name: "invalid PR number", url: "https://github.com/virtru/wgo/pull/abc", wantErr: true},
		{name: "invalid issue number", url: "https://github.com/virtru/wgo/issues/abc", wantErr: true},
		{name: "unsupported URL type", url: "https://github.com/virtru/wgo/actions", wantErr: true},
		{name: "PR URL missing number", url: "https://github.com/virtru/wgo/pull", wantErr: true},
		{name: "tree URL missing branch", url: "https://github.com/virtru/wgo/tree", wantErr: true},
		{name: "issues URL missing number", url: "https://github.com/virtru/wgo/issues", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseGitHubURL(tt.url)
			if tt.wantErr {
				assert.Error(t, err, "ParseGitHubURL() expected error")
				return
			}
			require.NoError(t, err, "ParseGitHubURL() unexpected error")
			assert.Equal(t, tt.wantOwner, got.Owner)
			assert.Equal(t, tt.wantRepo, got.Repo)
			assert.Equal(t, tt.wantType, got.Type)
			assert.Equal(t, tt.wantIdent, got.Identifier)
		})
	}
}

func TestSanitizeBranch(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"main", "main"},
		{"feature/auth", "feature-auth"},
		{"feature/auth/oauth", "feature-auth-oauth"},
		{"fix--double--dash", "fix-double-dash"},
		{"has spaces", "has-spaces"},
		{"special!@#chars", "special-chars"},
		{"feat/CCR-5186/redaction-(SEC-5879)", "feat-CCR-5186-redaction-SEC-5879"},
		{"-leading-dash", "leading-dash"},
		{"trailing-dash-", "trailing-dash"},
		{"a/very/long/branch/name/that/exceeds/the/sixty/character/limit/by/quite/a/bit", "a-very-long-branch-name-that-exceeds-the-sixty-character-lim"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := SanitizeBranch(tt.input)
			assert.Equal(t, tt.want, got, "SanitizeBranch(%q)", tt.input)
		})
	}
}

// IsPinBookmark decides whether a bookmark is wgo's to push. Claiming one that
// is not a pin silently drops the user's own work from --create-prs; failing to
// claim a real pin publishes a duplicate head ref and leaves a bookmark `wgo to`
// can no longer move. Both directions matter, so both are pinned down here.
func TestIsPinBookmark(t *testing.T) {
	reserved := []string{
		"pr-7-feature",
		"pr-123-a-very-long-slug",
		"pr-7-",               // SanitizeBranch collapses some head refs to nothing
		"pr-7-pr-8-confusing", // the slug may itself look like a pin
		"pr-0-x",
	}
	for _, name := range reserved {
		t.Run(name, func(t *testing.T) {
			assert.True(t, IsPinBookmark(name))
		})
	}

	theirs := []string{
		"pr-review-fixes", // starts with the prefix, but no PR number
		"pr-123",          // no slug separator: not a shape wgo produces
		"pr-",
		"pr--x", // empty number
		"pr",
		"feature/pr-7-x", // the prefix is anchored at the start
		"",
	}
	for _, name := range theirs {
		t.Run(name, func(t *testing.T) {
			assert.False(t, IsPinBookmark(name))
		})
	}
}

// Whatever PinBookmark writes, IsPinBookmark has to recognise — they are the
// two halves of one namespace and drift between them is the failure mode.
func TestPinBookmarkShape(t *testing.T) {
	assert.Equal(t, "pr-7-feature-auth", PinBookmark(7, "feature/auth"))
}

func TestPinBookmarkIsRecognised(t *testing.T) {
	for _, branch := range []string{"feature/auth", "main", "!!!", "", "pr-8-nested"} {
		name := PinBookmark(7, branch)
		assert.True(t, IsPinBookmark(name), "PinBookmark(7, %q) = %q", branch, name)
	}
}

func TestIssueBranchName(t *testing.T) {
	tests := []struct {
		number int
		title  string
		want   string
	}{
		{123, "Add auth to API", "123-add-auth-to-api"},
		{42, "Fix: login bug!", "42-fix-login-bug"},
		{1, "Simple", "1-simple"},
		{99, "  Trim  spaces  ", "99-trim-spaces"},
	}

	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			got := IssueBranchName(tt.number, tt.title)
			assert.Equal(t, tt.want, got, "IssueBranchName(%d, %q)", tt.number, tt.title)
		})
	}
}

func TestRepoCloneURL(t *testing.T) {
	got := RepoCloneURL("virtru", "wgo")
	assert.Equal(t, "https://github.com/virtru/wgo.git", got)
}
