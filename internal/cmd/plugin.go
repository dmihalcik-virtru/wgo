package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

// pluginRequest describes a candidate plugin invocation parsed from os.Args[1:].
type pluginRequest struct {
	name       string
	args       []string
	repoDir    string
	completion bool
}

// tryPluginDispatch checks whether args target an external `wgo-<subcmd>`
// plugin and, if so, executes it and returns (exitCode, true).
// When handled is false, the caller should proceed with rootCmd.Execute().
func tryPluginDispatch(root *cobra.Command, args []string) (int, bool) {
	req, ok := parsePluginRequest(root, args)
	if !ok {
		return 0, false
	}

	binPath, err := findPluginBinary(req.name)
	if err != nil {
		if req.name == "rig" && !req.completion {
			fmt.Fprintln(os.Stderr, "wgo rig is provided by the wgo-rig plugin, which was not found on PATH.")
			fmt.Fprintln(os.Stderr, "Install it with:")
			fmt.Fprintln(os.Stderr, "  go install github.com/dmihalcik-virtru/wgo/rig/cmd/wgo-rig@latest")
			fmt.Fprintln(os.Stderr, "Or from a local checkout of wgo:")
			fmt.Fprintln(os.Stderr, "  cd rig && go install ./cmd/wgo-rig")
			return 1, true
		}
		return 0, false
	}

	return runPlugin(binPath, req.args, req.repoDir), true
}

// parsePluginRequest inspects CLI arguments for a non-builtin subcommand that
// may be served by an external `wgo-<name>` binary.
func parsePluginRequest(root *cobra.Command, args []string) (pluginRequest, bool) {
	var repoDir string
	i := 0
	for i < len(args) {
		a := args[i]
		switch {
		case a == "-C" || a == "--repo":
			if i+1 >= len(args) {
				return pluginRequest{}, false
			}
			repoDir = args[i+1]
			i += 2
		case strings.HasPrefix(a, "-C="):
			repoDir = strings.TrimPrefix(a, "-C=")
			i++
		case strings.HasPrefix(a, "--repo="):
			repoDir = strings.TrimPrefix(a, "--repo=")
			i++
		case strings.HasPrefix(a, "-"):
			// Unknown or root-level flag (e.g. --help, --version): let Cobra handle it.
			return pluginRequest{}, false
		default:
			return resolvePluginTarget(root, a, args[i+1:], repoDir)
		}
	}
	return pluginRequest{}, false
}

func resolvePluginTarget(root *cobra.Command, cmdName string, rest []string, repoDir string) (pluginRequest, bool) {
	// `wgo help <plugin>` -> `wgo-<plugin> --help`
	if cmdName == "help" {
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
			return pluginRequest{}, false
		}
		target := rest[0]
		if !validPluginName(target) || isBuiltinCommand(root, target) {
			return pluginRequest{}, false
		}
		return pluginRequest{
			name:    target,
			args:    append(rest[1:], "--help"),
			repoDir: repoDir,
		}, true
	}

	// `wgo __complete <plugin> ...` -> `wgo-<plugin> __complete ...`
	if cmdName == cobra.ShellCompRequestCmd || cmdName == cobra.ShellCompNoDescRequestCmd {
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
			return pluginRequest{}, false
		}
		target := rest[0]
		if !validPluginName(target) || isBuiltinCommand(root, target) {
			return pluginRequest{}, false
		}
		return pluginRequest{
			name:       target,
			args:       append([]string{cmdName}, rest[1:]...),
			repoDir:    repoDir,
			completion: true,
		}, true
	}

	if !validPluginName(cmdName) || isBuiltinCommand(root, cmdName) {
		return pluginRequest{}, false
	}
	return pluginRequest{
		name:    cmdName,
		args:    rest,
		repoDir: repoDir,
	}, true
}

func validPluginName(name string) bool {
	if name == "" || strings.HasPrefix(name, "-") {
		return false
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return false
	}
	return true
}

func isBuiltinCommand(root *cobra.Command, name string) bool {
	switch name {
	case "help", "completion", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
		return true
	}
	for _, c := range root.Commands() {
		if c.Name() == name {
			return true
		}
		for _, alias := range c.Aliases {
			if alias == name {
				return true
			}
		}
	}
	return false
}

// findPluginBinary locates `wgo-<name>` on PATH, falling back to the directory
// containing the running `wgo` executable.
func findPluginBinary(name string) (string, error) {
	binName := "wgo-" + name
	if p, err := exec.LookPath(binName); err == nil {
		return p, nil
	}
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), binName)
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}

func runPlugin(binPath string, args []string, repoDir string) int {
	if repoDir != "" {
		info, err := os.Stat(repoDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: --repo %q: %v\n", repoDir, err)
			return 1
		}
		if !info.IsDir() {
			fmt.Fprintf(os.Stderr, "Error: --repo %q is not a directory\n", repoDir)
			return 1
		}
	}

	c := exec.Command(binPath, args...)
	c.Stdin = os.Stdin
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	if repoDir != "" {
		c.Dir = repoDir
	}

	// Let the child process handle Ctrl-C (e.g. rollback in wgo-rig new) while
	// the parent waits and propagates the child's exit code.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	defer signal.Stop(sigCh)

	if err := c.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "Error: failed to execute %s: %v\n", binPath, err)
		return 1
	}
	return 0
}
