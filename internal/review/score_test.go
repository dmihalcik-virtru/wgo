package review

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOutcome(t *testing.T) {
	assert.Equal(t, "in-flight", Outcome(false, "", "open", "2026-03-01T00:00:00Z", 0, d(2026, time.March, 30)))
	assert.Equal(t, "stalled", Outcome(false, "", "open", "2026-03-01T00:00:00Z", 0, d(2026, time.March, 31)))
	assert.Equal(t, "shipped", Outcome(false, "2026-03-02T00:00:00Z", "closed", "2026-03-01T00:00:00Z", 0, d(2026, time.March, 31)))
	assert.Equal(t, "shipped-with-rework", Outcome(false, "2026-03-02T00:00:00Z", "closed", "2026-03-01T00:00:00Z", 1, d(2026, time.March, 31)))
	assert.Equal(t, "reverted", Outcome(true, "2026-03-02T00:00:00Z", "closed", "2026-03-01T00:00:00Z", 0, d(2026, time.March, 31)))
	assert.Equal(t, "abandoned", Outcome(false, "", "closed", "2026-03-01T00:00:00Z", 0, d(2026, time.March, 31)))
}

func TestComplexity(t *testing.T) {
	band, score, drivers := Complexity(ComplexityInput{
		Title:            "feat: implement protocol",
		Base:             "feat-parent",
		Additions:        800,
		Deletions:        300,
		ChangedFiles:     20,
		Commits:          12,
		ReviewThreads:    6,
		ChangesRequested: 2,
	}, nil)
	// churn 1100 (+3), files 20 (+2), threads 10 (+2), commits 12 (+1), stacked (+1) = 9 -> XL
	assert.Equal(t, "XL", band)
	assert.Equal(t, 9, score)
	assert.Contains(t, drivers, "stacked on feat-parent")

	// Dependency bumps are capped at score 2 (band L).
	band, score, drivers = Complexity(ComplexityInput{
		Title:        "chore(deps): bump everything",
		Base:         "main",
		Additions:    5000,
		ChangedFiles: 60,
	}, nil)
	assert.Equal(t, "L", band)
	assert.Equal(t, 2, score)
	assert.Contains(t, drivers, "dependency bump (capped)")
}

func TestTicketsAndADF(t *testing.T) {
	assert.Equal(t, []string{"ABC-1", "DEF-22"}, TicketsIn("fix(ABC-1): something", "ABC-1 and DEF-22"))
	assert.Equal(t, []string{"168"}, GHIssueRefs("gh-168-feat-review"))

	adf := json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Hello "},{"type":"text","text":"world"}]},{"type":"paragraph","content":[{"type":"text","text":"Line two"}]}]}`)
	assert.Equal(t, "Hello world Line two", ADFText(adf, 600))
	assert.Equal(t, "Hello", ADFText(adf, 5))

	h := HoursBetween("2026-03-01T00:00:00Z", "2026-03-01T01:30:00Z")
	require.NotNil(t, h)
	assert.InDelta(t, 1.5, *h, 0.001)
}
