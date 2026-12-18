// Package cmd provides CLI commands for the wgo-rig plugin (`wgo rig`).
package cmd

import (
	"fmt"
	"os"
	"runtime/debug"

	"github.com/dmihalcik-virtru/wgo/internal/interrupt"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"

	repoFlag string
)

// Execute runs the wgo-rig CLI.
func Execute() {
	if err := rigCmd.Execute(); err != nil {
		os.Exit(interrupt.ExitCode(err))
	}
}

func init() {
	rigCmd.Version = getVersionString()
	rigCmd.CompletionOptions.DisableDefaultCmd = false
	rigCmd.CompletionOptions.HiddenDefaultCmd = false
	rigCmd.PersistentFlags().StringVarP(&repoFlag, "repo", "C", "",
		"Operate as if wgo rig were started in <dir> instead of the current directory")
}

// resolveCwd returns the directory context commands should operate on: the
// -C/--repo flag when set (validated to exist and be a directory), otherwise
// the process working directory.
func resolveCwd() (string, error) {
	if repoFlag == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("failed to get current directory: %w", err)
		}
		return cwd, nil
	}
	info, err := os.Stat(repoFlag)
	if err != nil {
		return "", fmt.Errorf("--repo %q: %w", repoFlag, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("--repo %q is not a directory", repoFlag)
	}
	return repoFlag, nil
}

// isTerminal reports whether stdout is connected to a terminal.
func isTerminal() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func getVersionString() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return fmt.Sprintf("%s (commit: %s, built: %s)", version, commit, date)
	}

	buildVersion := version
	buildCommit := commit
	buildDate := date

	if info.Main.Version != "" && info.Main.Version != "(devel)" {
		buildVersion = info.Main.Version
	}

	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			if setting.Value != "" {
				buildCommit = setting.Value
				if len(buildCommit) > 7 {
					buildCommit = buildCommit[:7]
				}
			}
		case "vcs.time":
			if setting.Value != "" {
				buildDate = setting.Value
			}
		}
	}

	return fmt.Sprintf("%s (commit: %s, built: %s)", buildVersion, buildCommit, buildDate)
}
