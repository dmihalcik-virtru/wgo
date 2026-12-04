package review

import (
	"fmt"
	"regexp"
)

// DefaultBotLogins are the vendor-neutral case-insensitive regexes matching
// automation and bot accounts in `wgo review`. Users can override them via
// `[review] bot_logins` or append org-specific accounts via
// `[review] extra_bot_logins` in ~/.wgo/config.toml.
var DefaultBotLogins = []string{
	`\[bot\]$`,
	`-bot$`,
	`-automation$`,
	`copilot`,
	`^coderabbit`,
	`^github-actions`,
	`^renovate`,
	`^dependabot`,
	`^gemini-code-assist$`,
	`^github-advanced-security$`,
}

// BotMatcher reports whether a GitHub login matches configured bot patterns.
type BotMatcher struct {
	patterns []*regexp.Regexp
}

var defaultBotMatcher = mustCompileBotMatcher(DefaultBotLogins, nil)

func mustCompileBotMatcher(base, extra []string) *BotMatcher {
	m, err := CompileBotMatcher(base, extra)
	if err != nil {
		panic(err)
	}
	return m
}

// DefaultBotMatcher returns a BotMatcher compiled from DefaultBotLogins.
func DefaultBotMatcher() *BotMatcher {
	return defaultBotMatcher
}

// CompileBotMatcher compiles base (or DefaultBotLogins when base is nil) plus
// extra case-insensitive regular expressions. An invalid pattern returns an
// error naming the offending expression.
func CompileBotMatcher(base, extra []string) (*BotMatcher, error) {
	if base == nil {
		base = DefaultBotLogins
	}
	out := make([]*regexp.Regexp, 0, len(base)+len(extra))
	for _, p := range base {
		re, err := regexp.Compile("(?i)" + p)
		if err != nil {
			return nil, fmt.Errorf("[review] bot_logins has %q, which is not a valid regular expression: %w", p, err)
		}
		out = append(out, re)
	}
	for _, p := range extra {
		re, err := regexp.Compile("(?i)" + p)
		if err != nil {
			return nil, fmt.Errorf("[review] extra_bot_logins has %q, which is not a valid regular expression: %w", p, err)
		}
		out = append(out, re)
	}
	return &BotMatcher{patterns: out}, nil
}

// Match reports whether login matches any compiled bot pattern.
func (m *BotMatcher) Match(login string) bool {
	if login == "" || m == nil {
		return false
	}
	for _, re := range m.patterns {
		if re.MatchString(login) {
			return true
		}
	}
	return false
}

// IsBot reports whether login looks like automation under DefaultBotLogins.
func IsBot(login string) bool {
	return defaultBotMatcher.Match(login)
}
