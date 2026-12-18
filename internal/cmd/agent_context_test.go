package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/jjtest"
	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentContextSessionStart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	main, _ := jjtest.NewRepo(t)
	ws := jjtest.NewWorkspace(t, main, "feature")
	const branch = "gh-140-context"
	jjtest.Bookmark(t, ws, branch, "@")
	// Leave the spec and subdirectory untracked: a snapshot would record them.
	specPath := filepath.Join(ws, "spec", "gh-140.md")
	require.NoError(t, os.Mkdir(filepath.Dir(specPath), 0o755))
	require.NoError(t, os.WriteFile(specPath, []byte("Spec body should not be injected"), 0o644))
	opCount := jjtest.OpCount(t, ws)

	s, err := store.New()
	require.NoError(t, err)
	ref := filepath.Base(main) + ":" + branch
	plan := fmt.Sprintf("# Plan\n\n## Tasks\n\n● Finished #%s\n○ Add context #%s\n\n## Active Branches\n\n- **%s** — session context\n\n## Efforts\n\n### Agent integration\n- %s\n", ref, ref, ref, ref)
	require.NoError(t, s.SavePlan(plan))
	for _, source := range []string{"startup", "resume", "compact"} {
		t.Run(source, func(t *testing.T) {
			if source == "compact" {
				plan = strings.Replace(plan, "Add context", "Verify refreshed context", 1)
				require.NoError(t, s.SavePlan(plan))
			}
			payload := fmt.Sprintf(`{"session_id":%q,"transcript_path":null,"cwd":%q,"permission_mode":"default","hook_event_name":"SessionStart","source":%q,"model":"gpt-5.4"}`, hookSessionID, filepath.Dir(specPath), source)
			var out bytes.Buffer
			writeSessionStartContext(strings.NewReader(payload), &out)
			var result map[string]map[string]string
			require.NoError(t, json.Unmarshal(out.Bytes(), &result))
			require.Len(t, result, 1)
			output := result["hookSpecificOutput"]
			assert.Equal(t, "SessionStart", output["hookEventName"])
			summary := output["additionalContext"]
			for _, want := range []string{filepath.Base(ws), branch, "Agent integration", "gh-140.md", s.PlanPath(), "(line 10)", "session context", "Next pending task:"} {
				assert.Contains(t, summary, want)
			}
			if source == "compact" {
				assert.Contains(t, summary, "Verify refreshed context")
				assert.NotContains(t, summary, "Add context")
			}
			assert.NotContains(t, summary, "Spec body")
			assert.NotContains(t, summary, "Finished")
		})
	}
	assert.Equal(t, opCount, jjtest.OpCount(t, ws))
	contents, err := os.ReadFile(s.PlanPath())
	require.NoError(t, err)
	assert.Equal(t, plan, string(contents))
	entries, err := os.ReadDir(s.BaseDir())
	require.NoError(t, err)
	require.Len(t, entries, 1, "context should not write state or create a lock")
}

func TestAgentContextMissingData(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	assert.Empty(t, agentContext(t.TempDir()))
	for _, payload := range []string{"not JSON", `{}`, `{"hook_event_name":"SessionStart","cwd":"."}`, `{"hook_event_name":"Stop","cwd":"/"}`} {
		var out bytes.Buffer
		writeSessionStartContext(strings.NewReader(payload), &out)
		assert.Empty(t, out.String())
	}
	repo, _ := jjtest.NewRepo(t)
	output := agentContext(repo)
	assert.Contains(t, output, "Workspace:")
	assert.NotContains(t, output, "Plan:")
	assert.NotContains(t, output, "Spec:")
	assert.NoDirExists(t, filepath.Join(os.Getenv("HOME"), ".wgo"))
}

func TestAgentContextOutputLimit(t *testing.T) {
	var summary string
	for range 40 {
		appendAgentContext(&summary, "Next pending task: %q", strings.Repeat("<&界\\", 30))
	}
	var out bytes.Buffer
	require.NoError(t, json.NewEncoder(&out).Encode(map[string]map[string]string{
		"hookSpecificOutput": {"hookEventName": "SessionStart", "additionalContext": summary},
	}))
	assert.LessOrEqual(t, out.Len(), agentContextMaxBytes)
	assert.Greater(t, out.Len(), agentContextMaxBytes/2)
}

func TestAgentContextWorkspaceGroup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	jjtest.RequireJJ(t)
	jjtest.SetIdentity(t)
	group := filepath.Join(t.TempDir(), "gh-140-shared")
	for _, name := range []string{"api", "web"} {
		member := filepath.Join(group, name)
		require.NoError(t, os.MkdirAll(member, 0o755))
		require.NoError(t, jj.NewCLI().GitInit(member, jj.InitOpts{}))
		jjtest.Bookmark(t, member, "context", "@")
	}
	path := filepath.Join(group, "api", "spec", "gh-140.md")
	require.NoError(t, os.Mkdir(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, nil, 0o644))
	s, err := store.New()
	require.NoError(t, err)
	require.NoError(t, s.SavePlan("# Plan\n\n## Tasks\n\n○ Add API hook #api:context\n○ Add web hook #web:context\n○ Unrelated #other:context\n"))
	summary := agentContext(group)
	assert.Contains(t, summary, "Workspace group:")
	assert.Contains(t, summary, `api"`)
	assert.Contains(t, summary, `web"`)
	assert.Contains(t, summary, "gh-140.md")
	assert.Contains(t, summary, "Add API hook")
	assert.Contains(t, summary, "Add web hook")
	assert.NotContains(t, summary, "Unrelated")
}
