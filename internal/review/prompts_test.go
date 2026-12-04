package review

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderAllPromptStages(t *testing.T) {
	stages := PromptStages()
	require.GreaterOrEqual(t, len(stages), 8)

	for _, st := range stages {
		body, err := RenderPrompt(st.Name, "")
		require.NoError(t, err, st.Name)
		assert.NotEmpty(t, body, st.Name)
		// Prompts must stay harness-independent and vendor-neutral.
		assert.NotContains(t, body, ".claude/", "%s must not reference .claude/", st.Name)
		assert.NotContains(t, body, "collect.py", "%s must not reference collect.py", st.Name)
		assert.NotContains(t, body, "slice.py", "%s must not reference slice.py", st.Name)
		assert.NotContains(t, body, "mcp__plugin_atlassian", "%s must not hardcode Claude MCP tool names", st.Name)
		assert.NotContains(t, body, "virtru-internal", "%s must not hardcode org bots", st.Name)
	}

	// Empty stage defaults to workflow.
	defBody, err := RenderPrompt("", "")
	require.NoError(t, err)
	wfBody, err := RenderPrompt("workflow", "")
	require.NoError(t, err)
	assert.Equal(t, wfBody, defBody)

	// Unknown stage returns an error listing valid stages.
	_, err = RenderPrompt("nonexistent", "")
	require.ErrorContains(t, err, "available stages:")
	require.ErrorContains(t, err, "slice-analyst")
}

func TestRenderPromptWithRunContext(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "2026-Q1")
	out, err := RenderPrompt("slice-analyst", dir)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, "## Run context\n"))
	assert.Contains(t, out, dir)
	assert.Contains(t, out, "`LABEL`: `2026-Q1`")
	assert.Contains(t, out, "# Slice Analyst")
}

func TestListRuns(t *testing.T) {
	wgoDir := t.TempDir()
	t.Setenv("WGO_REVIEW_CACHE", "")
	t.Setenv("YIR_CACHE", "")

	runs, err := ListRuns(wgoDir)
	require.NoError(t, err)
	assert.Empty(t, runs)

	r1 := filepath.Join(RunsDir(wgoDir), "2026-Q1")
	require.NoError(t, os.MkdirAll(filepath.Join(r1, "slices"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(r1, "cards"), 0o755))
	require.NoError(t, writeJSONAtomic(filepath.Join(r1, "coverage.json"), map[string]any{
		"me":     "dana",
		"period": []string{"2026-01-01", "2026-03-31"},
		"counts": map[string]int{"pr_authored": 12, "pr_reviewed": 8, "jira": 5},
	}))
	require.NoError(t, writeJSONAtomic(filepath.Join(r1, "slices", "index.json"), []map[string]any{{"id": "s1"}, {"id": "s2"}}))
	require.NoError(t, writeJSONAtomic(filepath.Join(r1, "cards", "s1.json"), map[string]any{"slice_id": "s1"}))
	reportPath := filepath.Join(wgoDir, "reviews", "2026-Q1.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(reportPath), 0o755))
	require.NoError(t, os.WriteFile(reportPath, []byte("# report\n"), 0o644))

	runs, err = ListRuns(wgoDir)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, "2026-Q1", runs[0].Label)
	assert.Equal(t, "dana", runs[0].Me)
	assert.Equal(t, []string{"2026-01-01", "2026-03-31"}, runs[0].Period)
	assert.Equal(t, 12, runs[0].PRsAuthored)
	assert.Equal(t, 8, runs[0].ReviewsGiven)
	assert.Equal(t, 2, runs[0].Slices)
	assert.Equal(t, 1, runs[0].Cards)
	assert.Equal(t, reportPath, runs[0].ReportPath)
}
