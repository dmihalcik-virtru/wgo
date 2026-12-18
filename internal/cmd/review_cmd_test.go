package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/github"
	"github.com/dmihalcik-virtru/wgo/internal/review"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubReviewGitHub struct{}

func (stubReviewGitHub) CurrentUser(context.Context) (string, error) { return "dana", nil }
func (stubReviewGitHub) SearchIssues(_ context.Context, _ string, _ int) (*review.GHSearchIssuesResp, error) {
	return &review.GHSearchIssuesResp{}, nil
}
func (stubReviewGitHub) SearchCommits(_ context.Context, _ string, _ int) (*review.GHSearchCommitsResp, error) {
	return &review.GHSearchCommitsResp{}, nil
}
func (stubReviewGitHub) GraphQLNodes(_ context.Context, _ string) ([]json.RawMessage, []github.GraphQLError, error) {
	return nil, nil, nil
}
func (stubReviewGitHub) UserTeams(context.Context) ([]review.GHTeam, error)        { return nil, nil }
func (stubReviewGitHub) OrgTeams(context.Context, string) ([]review.GHTeam, error) { return nil, nil }
func (stubReviewGitHub) TeamMembers(context.Context, string, string) ([]review.GHUser, error) {
	return nil, nil
}
func (stubReviewGitHub) RepoReleases(context.Context, string) ([]review.GHRelease, error) {
	return nil, nil
}

func TestRunReviewCollectSliceRunsAndPrompt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WGO_REVIEW_CACHE", "")
	t.Setenv("YIR_CACHE", "")
	zero := time.Duration(0)

	// 1. Collect writes a valid run directory and JSON summary.
	var out, errBuf bytes.Buffer
	err := runReviewCollect(context.Background(), &out, &errBuf, reviewCollectOpts{
		Period:      "2026-Q1",
		Sources:     "github",
		Now:         func() time.Time { return time.Date(2026, time.April, 10, 0, 0, 0, 0, time.UTC) },
		SearchPause: &zero,
		GitHub:      stubReviewGitHub{},
	})
	require.NoError(t, err)
	var cres review.CollectResult
	require.NoError(t, json.Unmarshal(out.Bytes(), &cres))
	assert.Equal(t, filepath.Join(home, ".wgo", "cache", "review", "runs", "2026-Q1"), cres.RunDir)
	assert.Equal(t, 0, cres.Errors)

	// Seed a PR row into the run so slice has real work items to index.
	prLine := `{"kind":"pr_authored","url":"https://github.com/acme/app/pull/1","repo":"acme/app","number":1,"title":"feat: widget","created":"2026-02-01T00:00:00Z","state":"closed","merged":"2026-02-02T00:00:00Z","outcome":"shipped","complexity":"M","tickets":[]}` + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(cres.RunDir, "ledger.jsonl"), []byte(prLine), 0o644))

	// 2. Slice defaults to the latest run and writes slices + stats.
	out.Reset()
	errBuf.Reset()
	require.NoError(t, runReviewSlice(&out, &errBuf, reviewSliceOpts{}))
	var sres review.SliceResult
	require.NoError(t, json.Unmarshal(out.Bytes(), &sres))
	assert.Equal(t, 1, sres.Slices)
	assert.Equal(t, 1, sres.WorkItems)
	assert.Contains(t, errBuf.String(), "using run ")

	// 3. Slice --focus builds focus-widget.json.
	out.Reset()
	errBuf.Reset()
	require.NoError(t, runReviewSlice(&out, &errBuf, reviewSliceOpts{Arg: "2026-Q1", Focus: "widget"}))
	var fres review.SliceResult
	require.NoError(t, json.Unmarshal(out.Bytes(), &fres))
	assert.Equal(t, 1, fres.Matched)
	assert.True(t, filepath.Base(fres.FocusFile) == "focus-widget.json")

	// 4. Runs lists 2026-Q1 in both table and JSON mode.
	out.Reset()
	require.NoError(t, runReviewRuns(&out, false))
	assert.Contains(t, out.String(), "2026-Q1")

	out.Reset()
	require.NoError(t, runReviewRuns(&out, true))
	var runs []review.RunSummary
	require.NoError(t, json.Unmarshal(out.Bytes(), &runs))
	require.Len(t, runs, 1)
	assert.Equal(t, "2026-Q1", runs[0].Label)
	assert.Equal(t, 1, runs[0].Slices)

	// 5. Prompt lists stages and renders stage prompts with --run latest.
	out.Reset()
	require.NoError(t, runReviewPrompt(&out, reviewPromptOpts{List: true}))
	assert.Contains(t, out.String(), "workflow")
	assert.Contains(t, out.String(), "slice-analyst")
	assert.Contains(t, out.String(), "evidence-auditor")

	out.Reset()
	require.NoError(t, runReviewPrompt(&out, reviewPromptOpts{Stage: "slice-analyst", Run: "latest"}))
	assert.Contains(t, out.String(), cres.RunDir)
	assert.Contains(t, out.String(), "# Slice Analyst")
}

func TestRunReviewCollectRejectsPeriodAndSinceTogether(t *testing.T) {
	err := runReviewCollect(context.Background(), &bytes.Buffer{}, &bytes.Buffer{}, reviewCollectOpts{
		Period:  "2026",
		Since:   "2026-01-01",
		Sources: "github",
	})
	require.ErrorContains(t, err, "not both")
}

func TestRunReviewGraphHonorsConfigExtraBots(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wgoDir := filepath.Join(home, ".wgo")
	require.NoError(t, os.MkdirAll(wgoDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wgoDir, "config.toml"),
		[]byte("[review]\nextra_bot_logins = ['^org-custom-bot$']\n"), 0o644))

	runDir := filepath.Join(wgoDir, "cache", "review", "runs", "2026-bots")
	require.NoError(t, os.MkdirAll(runDir, 0o755))
	line := `{"kind":"pr_authored","url":"https://github.com/o/r/pull/1","repo":"o/r","number":1,"title":"t","reviewers":{"org-custom-bot":{"APPROVED":1},"alice":{"APPROVED":1}}}` + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(runDir, "ledger.jsonl"), []byte(line), 0o644))

	var out bytes.Buffer
	require.NoError(t, runReviewGraph(&out, &bytes.Buffer{}, reviewGraphOpts{Arg: "2026-bots", Format: "json"}))
	var g review.Graph
	require.NoError(t, json.Unmarshal(out.Bytes(), &g))
	byID := map[string]review.Node{}
	for _, n := range g.Nodes {
		byID[n.ID] = n
	}
	assert.True(t, byID["person:org-custom-bot"].Bot)
	assert.False(t, byID["person:alice"].Bot)
}
