package cmd

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/virtru/wgo/internal/jj"
	"github.com/virtru/wgo/internal/store"
)

// trackCmd represents the `wgo track` command.
var trackCmd = &cobra.Command{
	Use:   "track [path]",
	Short: "Register a repository to track",
	Long:  `Register a git repository in the current or specified path to start tracking it.`,
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		path := "."
		if len(args) > 0 {
			path = args[0]
		}
		return trackRepository(path)
	},
}

func init() {
	rootCmd.AddCommand(trackCmd)
}

func trackRepository(path string) error {
	s, err := store.New()
	if err != nil {
		return fmt.Errorf("failed to create store: %w", err)
	}
	repoName, mainRoot, err := trackRepositoryWith(jj.NewCLI(), s, path)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Tracked: %s (%s)\n", repoName, mainRoot)
	return nil
}

func trackRepositoryWith(jjc jj.Client, s store.Store, path string) (repoName, mainRoot string, err error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", "", fmt.Errorf("failed to resolve path: %w", err)
	}

	if !jjc.IsRepo(absPath) {
		return "", "", fmt.Errorf("not a jj repository")
	}

	mainRoot, err = resolveMainRepo(jjc, absPath)
	if err != nil {
		return "", "", err
	}
	repoName = filepath.Base(mainRoot)
	remoteURL := originRemoteURL(jjc, mainRoot)

	if err := s.EnsureDir(); err != nil {
		return "", "", err
	}

	if err := s.MutateState(func(state *store.State) (bool, error) {
		state.AddRepo(mainRoot, remoteURL)
		return true, nil
	}); err != nil {
		return "", "", fmt.Errorf("failed to save state: %w", err)
	}

	return repoName, mainRoot, nil
}
