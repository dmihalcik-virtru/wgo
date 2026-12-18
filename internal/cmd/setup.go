package cmd

import (
	"fmt"
	"os"

	"github.com/dmihalcik-virtru/wgo/internal/opencode"
	"github.com/spf13/cobra"
)

var (
	opencodeUninstall bool
	opencodeDryRun    bool
	opencodeCheck     bool
	opencodeCommands  bool
)

// setupCmd groups optional, explicit installation steps.
var setupCmd = &cobra.Command{
	Use:   "setup",
	Short: "Optional integrations that wgo installs only when asked",
}

var setupOpenCodeCmd = &cobra.Command{
	Use:   "opencode",
	Short: "Install, check, or uninstall the OpenCode integration",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if opencodeCheck && (opencodeUninstall || opencodeDryRun) {
			return fmt.Errorf("--check cannot be combined with --uninstall or --dry-run")
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		in := opencode.Installer{
			Dir: opencode.ConfigDir(home, os.Getenv("OPENCODE_CONFIG_DIR"), os.Getenv("XDG_CONFIG_HOME")),
			Out: cmd.OutOrStdout(), DryRun: opencodeDryRun, Commands: opencodeCommands,
		}
		if opencodeCheck {
			issues := in.Check()
			if len(issues) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "OpenCode integration: healthy")
			}
			for _, issue := range issues {
				fmt.Fprintln(cmd.OutOrStdout(), issue)
			}
			if len(issues) > 0 {
				return fmt.Errorf("OpenCode integration has %d issue(s)", len(issues))
			}
			return nil
		}
		return in.Run(opencodeUninstall)
	},
}

func init() {
	setupOpenCodeCmd.Flags().BoolVar(&opencodeUninstall, "uninstall", false, "remove only files installed by wgo")
	setupOpenCodeCmd.Flags().BoolVar(&opencodeDryRun, "dry-run", false, "print planned changes without writing files")
	setupOpenCodeCmd.Flags().BoolVar(&opencodeCheck, "check", false, "check the integration without changing files")
	setupOpenCodeCmd.Flags().BoolVar(&opencodeCommands, "commands", true, "install slash commands (use --commands=false to skip)")
	setupCmd.AddCommand(setupOpenCodeCmd)
	rootCmd.AddCommand(setupCmd)
}
