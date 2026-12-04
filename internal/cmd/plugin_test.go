package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testRootForPlugins() *cobra.Command {
	root := &cobra.Command{Use: "wgo"}
	root.AddCommand(
		&cobra.Command{Use: "status", Aliases: []string{"st"}},
		&cobra.Command{Use: "doctor"},
	)
	return root
}

func TestParsePluginRequest(t *testing.T) {
	root := testRootForPlugins()

	t.Run("builtin command is not dispatched", func(t *testing.T) {
		_, ok := parsePluginRequest(root, []string{"status", "--json"})
		assert.False(t, ok)

		_, ok = parsePluginRequest(root, []string{"st"})
		assert.False(t, ok)

		_, ok = parsePluginRequest(root, []string{"completion", "zsh"})
		assert.False(t, ok)
	})

	t.Run("root flags are not dispatched", func(t *testing.T) {
		_, ok := parsePluginRequest(root, []string{"--help"})
		assert.False(t, ok)

		_, ok = parsePluginRequest(root, []string{"--version"})
		assert.False(t, ok)

		_, ok = parsePluginRequest(root, nil)
		assert.False(t, ok)
	})

	t.Run("unknown subcommand is candidate plugin", func(t *testing.T) {
		req, ok := parsePluginRequest(root, []string{"rig", "ls", "--format", "json"})
		require.True(t, ok)
		assert.Equal(t, "rig", req.name)
		assert.Equal(t, []string{"ls", "--format", "json"}, req.args)
		assert.Empty(t, req.repoDir)
		assert.False(t, req.completion)
	})

	t.Run("leading -C / --repo is captured", func(t *testing.T) {
		req, ok := parsePluginRequest(root, []string{"-C", "/tmp/work", "rig", "show"})
		require.True(t, ok)
		assert.Equal(t, "rig", req.name)
		assert.Equal(t, []string{"show"}, req.args)
		assert.Equal(t, "/tmp/work", req.repoDir)

		req, ok = parsePluginRequest(root, []string{"--repo=/tmp/work", "rig", "show"})
		require.True(t, ok)
		assert.Equal(t, "/tmp/work", req.repoDir)
	})

	t.Run("help <plugin> forwards --help", func(t *testing.T) {
		req, ok := parsePluginRequest(root, []string{"help", "rig"})
		require.True(t, ok)
		assert.Equal(t, "rig", req.name)
		assert.Equal(t, []string{"--help"}, req.args)

		_, ok = parsePluginRequest(root, []string{"help", "status"})
		assert.False(t, ok)
	})

	t.Run("__complete <plugin> forwards completion request", func(t *testing.T) {
		req, ok := parsePluginRequest(root, []string{"__complete", "rig", "show", ""})
		require.True(t, ok)
		assert.Equal(t, "rig", req.name)
		assert.Equal(t, []string{"__complete", "show", ""}, req.args)
		assert.True(t, req.completion)

		_, ok = parsePluginRequest(root, []string{"__complete", "status", ""})
		assert.False(t, ok)
	})

	t.Run("path traversal names are rejected", func(t *testing.T) {
		_, ok := parsePluginRequest(root, []string{"../evil"})
		assert.False(t, ok)

		_, ok = parsePluginRequest(root, []string{"foo/bar"})
		assert.False(t, ok)
	})
}

func TestTryPluginDispatchExecutesPluginOnPATH(t *testing.T) {
	root := testRootForPlugins()
	binDir := t.TempDir()
	workDir := t.TempDir()
	outFile := filepath.Join(t.TempDir(), "out.txt")

	pluginPath := filepath.Join(binDir, "wgo-demo")
	script := "#!/bin/sh\nprintf '%s|%s' \"$(pwd -P)\" \"$*\" > \"" + outFile + "\"\nexit 0\n"
	require.NoError(t, os.WriteFile(pluginPath, []byte(script), 0o755))

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	code, handled := tryPluginDispatch(root, []string{"-C", workDir, "demo", "hello", "world"})
	assert.True(t, handled)
	assert.Equal(t, 0, code)

	got, err := os.ReadFile(outFile)
	require.NoError(t, err)
	realWorkDir, err := filepath.EvalSymlinks(workDir)
	require.NoError(t, err)
	assert.Equal(t, realWorkDir+"|hello world", string(got))
}

func TestTryPluginDispatchPropagatesExitCode(t *testing.T) {
	root := testRootForPlugins()
	binDir := t.TempDir()
	pluginPath := filepath.Join(binDir, "wgo-failer")
	require.NoError(t, os.WriteFile(pluginPath, []byte("#!/bin/sh\nexit 42\n"), 0o755))

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	code, handled := tryPluginDispatch(root, []string{"failer"})
	assert.True(t, handled)
	assert.Equal(t, 42, code)
}

func TestTryPluginDispatchMissingRigPrintsHint(t *testing.T) {
	root := testRootForPlugins()
	t.Setenv("PATH", t.TempDir())

	code, handled := tryPluginDispatch(root, []string{"rig", "ls"})
	assert.True(t, handled)
	assert.Equal(t, 1, code)
}
