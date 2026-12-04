package review

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testPRRow(url string, overrides map[string]any) map[string]any {
	r := map[string]any{
		"kind":               "pr_authored",
		"url":                url,
		"repo":               "o/r",
		"title":              "work",
		"created":            "2026-03-01T00:00:00Z",
		"state":              "closed",
		"merged":             "2026-03-02T00:00:00Z",
		"tickets":            []any{},
		"complexity":         "L",
		"complexity_drivers": []any{},
		"outcome":            "shipped",
	}
	for k, v := range overrides {
		r[k] = v
	}
	return r
}

func testJiraRow(key string, overrides map[string]any) map[string]any {
	r := map[string]any{
		"kind":       "jira",
		"key":        key,
		"summary":    key,
		"signals":    []any{"resolved"},
		"resolution": "Done",
		"url":        key,
	}
	for k, v := range overrides {
		r[k] = v
	}
	return r
}

func TestBuildItemsStackingAndTrunks(t *testing.T) {
	// A release PR (develop -> main) must not chain unrelated feature PRs based on develop.
	release := testPRRow("https://github.com/o/r/pull/1", map[string]any{"head": "develop", "base": "main"})
	a := testPRRow("https://github.com/o/r/pull/2", map[string]any{"head": "feat-a", "base": "develop"})
	b := testPRRow("https://github.com/o/r/pull/3", map[string]any{"head": "feat-b", "base": "develop"})
	assert.Len(t, BuildItems([]map[string]any{release, a, b}), 3)

	// Stacked PRs on a feature head chain into one work item.
	s1 := testPRRow("https://github.com/o/r/pull/1", map[string]any{"head": "feat-a", "base": "main"})
	s2 := testPRRow("https://github.com/o/r/pull/2", map[string]any{"head": "feat-b", "base": "feat-a"})
	assert.Len(t, BuildItems([]map[string]any{s1, s2}), 1)
}

func TestSummarizeItemOutcomesAndBands(t *testing.T) {
	assert.Equal(t, "filed", SummarizeItem([]map[string]any{testJiraRow("ABC-1", map[string]any{"signals": []any{"reported"}})}).Outcome)
	assert.Equal(t, "shipped", SummarizeItem([]map[string]any{testJiraRow("ABC-1", nil)}).Outcome)
	assert.Equal(t, "abandoned", SummarizeItem([]map[string]any{testJiraRow("ABC-1", map[string]any{"resolution": "Won't Do"})}).Outcome)

	// One shipped PR must not hide a reverted sibling.
	reverted := SummarizeItem([]map[string]any{
		testPRRow("https://github.com/o/r/pull/1", nil),
		testPRRow("https://github.com/o/r/pull/2", map[string]any{"outcome": "reverted"}),
	})
	assert.Equal(t, "shipped-with-rework", reverted.Outcome)
	assert.Equal(t, "reverted", SummarizeItem([]map[string]any{testPRRow("https://github.com/o/r/pull/2", map[string]any{"outcome": "reverted"})}).Outcome)

	// Unenriched PRs do not set the band and record a driver note.
	it := SummarizeItem([]map[string]any{
		testPRRow("https://github.com/o/r/pull/1", map[string]any{"complexity": "M"}),
		testPRRow("https://github.com/o/r/pull/2", map[string]any{"complexity": nil, "complexity_drivers": []any{"not enriched"}}),
	})
	assert.Equal(t, "M", it.Complexity)
	assert.Contains(t, it.ComplexityDrivers, "1 PRs not enriched")
}

func TestFocusScore(t *testing.T) {
	it := SummarizeItem([]map[string]any{
		testJiraRow("ABC-2", map[string]any{"parent": "ABC-100", "summary": "zip work"}),
	})
	assert.Equal(t, 1, FocusScore(it, "abc-100"))
	assert.Equal(t, 1, FocusScore(it, "zip, nothing"))
	assert.Equal(t, 2, FocusScore(it, "zip, abc-100"))
}

func TestSliceRunEndToEndAndCardCacheReuse(t *testing.T) {
	runsDir := t.TempDir()
	oldRun := filepath.Join(runsDir, "2026-to-2026-03-01")
	newRun := filepath.Join(runsDir, "2026-to-2026-03-15")
	require.NoError(t, os.MkdirAll(oldRun, 0o755))
	require.NoError(t, os.MkdirAll(newRun, 0o755))

	rows := []map[string]any{
		testPRRow("https://github.com/acme/api/pull/1", map[string]any{"repo": "acme/api", "tickets": []any{"TEAM-1"}, "title": "feat: zip64", "additions": 300, "deletions": 20}),
		testPRRow("https://github.com/acme/api/pull/2", map[string]any{"repo": "acme/api", "tickets": []any{"TEAM-2"}, "title": "feat: zip64 part 2"}),
		testPRRow("https://github.com/acme/api/pull/3", map[string]any{"repo": "acme/api", "tickets": []any{"TEAM-3"}, "title": "feat: zip64 part 3"}),
		testJiraRow("TEAM-1", map[string]any{"parent": "TEAM-100", "parent_summary": "ZIP64 Epic", "story_points": float64(5)}),
		testJiraRow("TEAM-2", map[string]any{"parent": "TEAM-100", "parent_summary": "ZIP64 Epic"}),
		testJiraRow("TEAM-3", map[string]any{"parent": "TEAM-100", "parent_summary": "ZIP64 Epic"}),
		{
			"kind": "pr_reviewed", "url": "https://github.com/acme/api/pull/99", "repo": "acme/api",
			"title": "fix: review me", "author": "acme-internal", "created": "2026-03-02T00:00:00Z",
			"my_review_states": map[string]any{"APPROVED": 1}, "my_review_comments": 2,
		},
	}
	for _, dir := range []string{oldRun, newRun} {
		require.NoError(t, writeJSONLAtomic(filepath.Join(dir, "ledger.jsonl"), rows))
		require.NoError(t, writeJSONAtomic(filepath.Join(dir, "people.json"), People{
			Counterparts: map[string]Counterpart{"alice": {ReviewedMyPRs: 2}},
			Teams:        map[string][]string{"alice": {"acme/core"}},
			MyTeams:      []string{"acme/core"},
		}))
		require.NoError(t, writeJSONAtomic(filepath.Join(dir, "coverage.json"), map[string]any{"me": "dana"}))
	}
	require.NoError(t, os.Chtimes(oldRun, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)))

	bots, err := CompileBotMatcher(nil, []string{`^acme-internal$`})
	require.NoError(t, err)

	// Slice oldRun first to get its epic slice hash, then write a simulated card into oldRun/cards/.
	resOld, err := SliceRun(SliceOptions{RunDir: oldRun, Bots: bots})
	require.NoError(t, err)
	require.Len(t, resOld.Entries, 1)
	assert.Equal(t, "epic-TEAM-100", resOld.Entries[0].ID)

	cardBody := map[string]any{"slice_id": "epic-TEAM-100", "hash": resOld.Entries[0].Hash, "story": "shipped zip64"}
	require.NoError(t, writeJSONAtomic(filepath.Join(oldRun, "cards", "epic-TEAM-100.json"), cardBody))

	// Slice newRun with ReuseCards=true: should copy the matching card and mark card_cached=true!
	resNew, err := SliceRun(SliceOptions{RunDir: newRun, ReuseCards: true, Bots: bots})
	require.NoError(t, err)
	assert.Equal(t, 1, resNew.ReusedCards)
	assert.Equal(t, 1, resNew.CachedCards)
	assert.True(t, resNew.Entries[0].CardCached)
	_, err = os.Stat(filepath.Join(newRun, "cards", "epic-TEAM-100.json"))
	require.NoError(t, err)

	// Verify review digest honors custom BotMatcher.
	var digest struct {
		ByAuthor []struct {
			Login string `json:"login"`
			Bot   bool   `json:"bot"`
		} `json:"by_author"`
	}
	rawDigest, err := os.ReadFile(filepath.Join(newRun, "reviews", "acme.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(rawDigest, &digest))
	require.Len(t, digest.ByAuthor, 1)
	assert.Equal(t, "acme-internal", digest.ByAuthor[0].Login)
	assert.True(t, digest.ByAuthor[0].Bot)

	// Verify --focus writes focus-zip64.json.
	focusRes, err := SliceRun(SliceOptions{RunDir: newRun, Focus: "zip64, TEAM-100", Bots: bots})
	require.NoError(t, err)
	assert.Equal(t, 3, focusRes.Matched)
	assert.Equal(t, filepath.Join(newRun, "slices", "focus-zip64.json"), focusRes.FocusFile)
}
