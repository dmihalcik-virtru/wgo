package cmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/rig/internal/rig"
	"github.com/spf13/cobra"
)

type doctorFinding struct {
	Repo      string
	Workspace string
	Issue     string
}

var rigDoctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "Check rigs for missing, moved, or unreadable checkouts",
	Long: `Report rig checkouts that no longer sit on the commit their rig.toml pinned.

Read-only: reports findings and names the recovery command (` + "`jj edit`" + ` or
` + "`wgo rig sync`" + `) without moving any working copy.`,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runRigDoctor()
	},
}

func init() {
	rigCmd.AddCommand(rigDoctorCmd)
}

func runRigDoctor() error {
	if err := config.Init(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	cfg := config.Get()
	roClient := jj.NewCLI().ReadOnly()
	findings := checkRigs(roClient, cfg)
	if len(findings) == 0 {
		fmt.Println("All rigs look healthy.")
		return nil
	}
	for _, f := range findings {
		if f.Workspace != "" {
			fmt.Printf("  %s [%s]\n    %s\n", f.Repo, f.Workspace, f.Issue)
		} else {
			fmt.Printf("  %s\n    %s\n", f.Repo, f.Issue)
		}
	}
	os.Exit(1)
	return nil
}

// checkRigs reports rig checkouts that no longer sit on the commit their
// rig.toml pinned.
func checkRigs(p rig.Pinned, cfg *config.Config) []doctorFinding {
	rigDir := strings.TrimSpace(cfg.Rig.Dir)
	if rigDir == "" {
		return nil
	}
	manifests, err := rig.List(rigDir)
	if err != nil {
		return []doctorFinding{{Repo: rigDir, Issue: fmt.Sprintf("listing rigs failed: %v", err)}}
	}

	var findings []doctorFinding
	for _, m := range manifests {
		for _, cond := range rig.Inspect(p, m.Manifest, m.Root) {
			if cond.OK() {
				continue
			}
			findings = append(findings, doctorFinding{
				Repo:      m.Root,
				Workspace: cond.Checkout.Dir,
				Issue:     rigConditionIssue(cond),
			})
		}
	}
	return findings
}

func rigConditionIssue(c rig.Condition) string {
	switch c.Health {
	case rig.HealthMissing:
		return fmt.Sprintf("checkout directory is missing; restore it with `wgo rig sync %s`", c.Rig)
	case rig.HealthMoved:
		return fmt.Sprintf("moved off its pin: %s is pinned to %s but sits on %s.\n"+
			"    put it back with `jj -R %s edit %s`, or re-materialise it with `wgo rig sync %s`",
			c.Checkout.Repo, rigPin(c.Checkout), shortCommitID(c.At),
			c.Path, shortCommitID(c.Checkout.Commit), c.Rig)
	case rig.HealthUnreadable:
		return fmt.Sprintf("could not read the checkout: %s", c.Detail)
	default:
		return string(c.Health)
	}
}
