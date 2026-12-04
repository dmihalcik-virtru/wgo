package review

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBotMatcherDefaults(t *testing.T) {
	for _, login := range []string{
		"dependabot[bot]",
		"foo-bot",
		"ci-automation",
		"opentdf-automation",
		"copilot-swe-agent",
		"coderabbitai",
		"github-actions",
		"renovate",
		"gemini-code-assist",
		"github-advanced-security",
	} {
		assert.True(t, IsBot(login), "expected default bot: %s", login)
	}

	for _, login := range []string{
		"",
		"alice",
		"talbot",
		"abbot",
		"automationist",
		"c-r33d",
		"strantalis",
		// Org-specific accounts must not be hardcoded in vendor-neutral defaults.
		"virtru-internal",
		"virtru-contents-and-pr-rw",
	} {
		assert.False(t, IsBot(login), "expected human (non-default-bot): %s", login)
	}
}

func TestCompileBotMatcherExtraAndOverride(t *testing.T) {
	// nil base uses defaults + extra patterns
	m, err := CompileBotMatcher(nil, []string{`^acme-internal$`, `^acme-pr-rw$`})
	require.NoError(t, err)
	assert.True(t, m.Match("dependabot[bot]"))
	assert.True(t, m.Match("acme-internal"))
	assert.True(t, m.Match("ACME-PR-RW"))
	assert.False(t, m.Match("alice"))

	// non-nil base replaces defaults
	custom, err := CompileBotMatcher([]string{`^only-this-bot$`}, nil)
	require.NoError(t, err)
	assert.True(t, custom.Match("only-this-bot"))
	assert.False(t, custom.Match("dependabot[bot]"))

	// empty non-nil base disables all default bots
	none, err := CompileBotMatcher([]string{}, nil)
	require.NoError(t, err)
	assert.False(t, none.Match("dependabot[bot]"))

	// invalid regex names the offending pattern
	_, err = CompileBotMatcher(nil, []string{`[invalid`})
	require.ErrorContains(t, err, `[invalid`)
	_, err = CompileBotMatcher([]string{`(unclosed`}, nil)
	require.ErrorContains(t, err, `(unclosed`)
}
