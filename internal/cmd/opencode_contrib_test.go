package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/proc"
	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentHookOpenCodeLifecycle verifies the exact JSON payload contract sent
// by contrib/opencode/plugins/wgo/jj.ts (sendAgentHook) across SessionStart,
// UserPromptSubmit, PostToolUse (including multi-repo Focus tracking),
// Notification, Interrupt, Stop, and SessionEnd.
func TestAgentHookOpenCodeLifecycle(t *testing.T) {
	e := newAgentEnv(t)
	e.procs[fakeClaudePID] = proc.Info{PID: fakeClaudePID, PPID: 1, Name: "opencode", Start: fakeClaudeTok}

	// Simulate a multi-repo workspace group folder holding a real .jj child
	// workspace so editedWorkspace resolves Focus on PostToolUse file edits.
	groupRoot := filepath.Join(t.TempDir(), "group")
	childWS := filepath.Join(groupRoot, "api")
	require.NoError(t, os.MkdirAll(filepath.Join(childWS, ".jj"), 0o755))
	e.workspaces[groupRoot] = workspaceInfo{Root: groupRoot}
	e.workspaces[childWS] = workspaceInfo{Root: childWS, Repo: "/mains/api", Branch: "gh-149-api", BranchKnown: true}

	const sessionID = "ses_dcd690ff8ffek1qGWY3IlIMgcY"
	send := func(event, cwd, editedFilePath string) {
		t.Helper()
		payload := map[string]any{
			"session_id":      sessionID,
			"hook_event_name": event,
			"cwd":             cwd,
		}
		if editedFilePath != "" {
			payload["tool_name"] = "edit"
			payload["tool_input"] = map[string]string{"path": editedFilePath}
		}
		raw, err := json.Marshal(payload)
		require.NoError(t, err)
		require.NoError(t, runAgentHook(bytes.NewReader(raw), event, "opencode"))
		e.advance(time.Second)
	}

	send("SessionStart", groupRoot, "")
	sess := loadState(t).GetAgentSession(sessionID)
	require.NotNil(t, sess)
	assert.Equal(t, "opencode", sess.Tool)
	assert.Equal(t, store.AgentWaiting, sess.Status)
	assert.Equal(t, groupRoot, sess.WorktreePath)
	assert.Equal(t, fakeClaudePID, sess.PID)
	assert.Equal(t, fakeClaudeTok, sess.ProcStart)

	send("UserPromptSubmit", groupRoot, "")
	assert.Equal(t, store.AgentWorking, loadState(t).GetAgentSession(sessionID).Status)

	send("PostToolUse", groupRoot, filepath.Join(childWS, "handler.go"))
	sess = loadState(t).GetAgentSession(sessionID)
	require.NotNil(t, sess)
	assert.Equal(t, store.AgentWorking, sess.Status)
	assert.Equal(t, childWS, sess.Focus)
	assert.Equal(t, "/mains/api", sess.RepoPath)
	assert.Equal(t, "gh-149-api", sess.Branch)

	send("Notification", groupRoot, "")
	assert.Equal(t, store.AgentWaiting, loadState(t).GetAgentSession(sessionID).Status)

	send("UserPromptSubmit", groupRoot, "")
	send("Interrupt", groupRoot, "")
	assert.Equal(t, store.AgentWaiting, loadState(t).GetAgentSession(sessionID).Status)

	send("UserPromptSubmit", groupRoot, "")
	send("Stop", groupRoot, "")
	assert.Equal(t, store.AgentWaiting, loadState(t).GetAgentSession(sessionID).Status)

	send("SessionEnd", groupRoot, "")
	assert.Nil(t, loadState(t).GetAgentSession(sessionID))
}

// TestOpenCodeContribLayoutAndSync verifies that contrib/opencode/ preserves
// OpenCode V2's package.json-free runtime directory invariant (so Host.resolve
// loads plugins/wgo directly without Bun/Vite at runtime) and keeps runtime
// sources byte-identical to plugin-src/src/.
func TestOpenCodeContribLayoutAndSync(t *testing.T) {
	contribDir := filepath.Clean(filepath.Join("..", "..", "contrib", "opencode"))
	runtimeDir := filepath.Join(contribDir, "plugins", "wgo")
	buildDir := filepath.Join(contribDir, "plugin-src")
	commandsDir := filepath.Join(contribDir, "commands")

	// 1. Runtime plugin directory and its ancestors must not have package.json,
	// so OpenCode's Host.resolve loads index.ts/tui.tsx/rpc.ts/gui-experimental.cjs directly.
	for _, dir := range []string{runtimeDir, filepath.Join(contribDir, "plugins"), contribDir} {
		_, err := os.Stat(filepath.Join(dir, "package.json"))
		assert.True(t, os.IsNotExist(err), "%s must not contain package.json", dir)
	}

	// 2. Runtime TypeScript/TSX sources must match plugin-src/src/ byte-for-byte.
	for _, name := range []string{"index.ts", "jj.ts", "rpc.ts", "tui.tsx"} {
		srcBytes, err := os.ReadFile(filepath.Join(buildDir, "src", name))
		require.NoError(t, err, "missing build source %s", name)
		rtBytes, err := os.ReadFile(filepath.Join(runtimeDir, name))
		require.NoError(t, err, "missing runtime plugin file %s", name)
		assert.Equal(t, string(srcBytes), string(rtBytes), "contrib/opencode/plugins/wgo/%s is out of sync with plugin-src/src/%s; run `bun run build` in contrib/opencode/plugin-src", name, name)
	}

	// 3. Prebuilt GUI bundle and GUI source must be present and non-empty.
	guiBundle, err := os.ReadFile(filepath.Join(runtimeDir, "gui-experimental.cjs"))
	require.NoError(t, err)
	assert.NotEmpty(t, guiBundle)
	assert.Contains(t, string(guiBundle), "ComposerPill")

	guiSrc, err := os.ReadFile(filepath.Join(buildDir, "src", "gui.tsx"))
	require.NoError(t, err)
	assert.NotEmpty(t, guiSrc)

	// 4. Build workspace files and node_modules gitignore must exist.
	for _, rel := range []string{"package.json", "tsconfig.json", "vite.config.ts"} {
		info, statErr := os.Stat(filepath.Join(buildDir, rel))
		require.NoError(t, statErr, "missing %s", rel)
		assert.Greater(t, info.Size(), int64(0))
	}
	gitignoreBytes, err := os.ReadFile(filepath.Join(contribDir, ".gitignore"))
	require.NoError(t, err)
	assert.Contains(t, string(gitignoreBytes), "node_modules/")

	// 5. Slash commands and setup docs must exist with valid frontmatter.
	for _, cmdFile := range []string{"wgo.md", "wgo-to.md", "jj-split.md", "wgo-doctor.md", "wgo-review.md"} {
		raw, readErr := os.ReadFile(filepath.Join(commandsDir, cmdFile))
		require.NoError(t, readErr, "missing slash command %s", cmdFile)
		text := string(raw)
		assert.True(t, strings.HasPrefix(text, "---\ndescription:"), "%s should begin with description frontmatter", cmdFile)
	}

	for _, docFile := range []string{"README.md", "cli.json", "AGENTS.md"} {
		raw, readErr := os.ReadFile(filepath.Join(contribDir, docFile))
		require.NoError(t, readErr, "missing %s", docFile)
		assert.NotEmpty(t, raw)
	}
}
