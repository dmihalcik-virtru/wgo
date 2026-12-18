package cmd

import (
	"fmt"
	"io"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/store"
)

// staleWorkspaceFix describes a stale jj workspace detected during doctor
// inspection and whether it is eligible for `jj workspace update-stale`.
type staleWorkspaceFix struct {
	Repo       string
	Workspace  string
	Path       string
	ChangeID   string // @ change_id before UpdateStale (used to detect divergent commits)
	OpID       string // operation ID recorded by the stale working copy
	SkipReason string // non-empty when remediation must be skipped (e.g. live agent session)
}

// doctorFixPlan is the complete, read-only plan of safe remediations `wgo
// doctor --fix` can perform (or preview with `--dry-run`).
type doctorFixPlan struct {
	StatePlan       StateRepoPlan
	StaleWorkspaces []staleWorkspaceFix
}

// HasActions reports whether the plan contains any state or workspace actions
// (including skipped workspaces that should be reported in --dry-run).
func (p doctorFixPlan) HasActions() bool {
	return p.StatePlan.HasFixes() || len(p.StaleWorkspaces) > 0
}

// doctorFixOpts configures runDoctorFix.
type doctorFixOpts struct {
	DryRun      bool
	Now         func() time.Time
	AgentPolicy store.AgentPolicy
	Out         io.Writer
}

// staleFixOutcome records what runDoctorFix did (or would do) for one stale
// workspace.
type staleFixOutcome struct {
	Fix             staleWorkspaceFix
	Updated         bool
	Skipped         bool
	DivergentCommit string // short commit ID when UpdateStale preserved unsnapshotted edits in a divergent commit
	Err             error
}

// doctorFixResult summarizes the outcomes of runDoctorFix.
type doctorFixResult struct {
	PrunedState   []StateRepoEntry
	MigratedState []StateRepoEntry
	StaleOutcomes []staleFixOutcome
}

// runDoctorFix applies (or previews when opts.DryRun is true) safe doctor
// remediations: pruning/migrating stale state.json entries and running
// `jj workspace update-stale` on stale working copies that have no live agent
// session.
func runDoctorFix(client jj.Client, s store.Store, cfg *config.Config, opts doctorFixOpts) (doctorFixResult, error) {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	policy := opts.AgentPolicy
	if policy == (store.AgentPolicy{}) {
		policy = agentPolicy()
	}

	state, err := s.LoadState()
	if err != nil {
		return doctorFixResult{}, err
	}

	_, plan := inspectDoctor(client, state, cfg, now(), policy)
	if !plan.HasActions() {
		if opts.DryRun && opts.Out != nil {
			fmt.Fprintln(opts.Out, "doctor: nothing to fix")
		}
		return doctorFixResult{}, nil
	}

	var res doctorFixResult

	if opts.DryRun {
		for _, e := range plan.StatePlan.Entries {
			switch e.Kind {
			case StateActionPrune:
				res.PrunedState = append(res.PrunedState, e)
				if opts.Out != nil {
					fmt.Fprintf(opts.Out, "doctor: would prune stale state.json entry %s\n", e.Path)
				}
			case StateActionMigrate:
				res.MigratedState = append(res.MigratedState, e)
				if opts.Out != nil {
					fmt.Fprintf(opts.Out, "doctor: would migrate state.json entry %s -> %s\n", e.Path, e.MainRoot)
				}
			}
		}
		for _, sw := range plan.StaleWorkspaces {
			outcome := staleFixOutcome{Fix: sw, Skipped: sw.SkipReason != ""}
			res.StaleOutcomes = append(res.StaleOutcomes, outcome)
			if opts.Out != nil {
				if outcome.Skipped {
					fmt.Fprintf(opts.Out, "doctor: would skip stale workspace %s (%s)\n", sw.Path, sw.SkipReason)
				} else {
					fmt.Fprintf(opts.Out, "doctor: would update stale workspace %s (jj -R %s workspace update-stale)\n", sw.Path, sw.Path)
				}
			}
		}
		return res, nil
	}

	if plan.StatePlan.HasFixes() {
		if err := s.MutateState(func(st *store.State) (bool, error) {
			res.PrunedState, res.MigratedState = plan.StatePlan.Apply(st)
			return len(res.PrunedState) > 0 || len(res.MigratedState) > 0, nil
		}); err != nil {
			return res, fmt.Errorf("failed to update state: %w", err)
		}
		if opts.Out != nil {
			for _, e := range res.PrunedState {
				fmt.Fprintf(opts.Out, "doctor: pruned stale state.json entry %s\n", e.Path)
			}
			for _, e := range res.MigratedState {
				fmt.Fprintf(opts.Out, "doctor: migrated state.json entry %s -> %s\n", e.Path, e.MainRoot)
			}
		}
	}

	roClient := readOnlyJJ(client)
	for _, sw := range plan.StaleWorkspaces {
		if sw.SkipReason != "" {
			res.StaleOutcomes = append(res.StaleOutcomes, staleFixOutcome{Fix: sw, Skipped: true})
			if opts.Out != nil {
				fmt.Fprintf(opts.Out, "doctor: skipped stale workspace %s (%s)\n", sw.Path, sw.SkipReason)
			}
			continue
		}

		if err := client.UpdateStale(sw.Path); err != nil {
			res.StaleOutcomes = append(res.StaleOutcomes, staleFixOutcome{Fix: sw, Err: err})
			if opts.Out != nil {
				fmt.Fprintf(opts.Out, "doctor: failed to update stale workspace %s: %s\n", sw.Path, jj.BriefError(err))
			}
			continue
		}

		outcome := staleFixOutcome{Fix: sw, Updated: true}
		if sw.ChangeID != "" {
			if kept, logErr := roClient.Log(sw.Path, "change_id("+sw.ChangeID+") ~ empty() ~ @"); logErr == nil && len(kept) > 0 {
				cid := kept[0].CommitID
				outcome.DivergentCommit = cid[:min(12, len(cid))]
			}
		}
		res.StaleOutcomes = append(res.StaleOutcomes, outcome)

		if opts.Out != nil {
			if outcome.DivergentCommit != "" {
				fmt.Fprintf(opts.Out, "doctor: updated stale workspace %s (warning: preserved unsnapshotted edits in divergent commit %s; review with `jj -R %s show %s`)\n",
					sw.Path, outcome.DivergentCommit, sw.Path, outcome.DivergentCommit)
			} else {
				fmt.Fprintf(opts.Out, "doctor: updated stale workspace %s\n", sw.Path)
			}
		}
	}

	return res, nil
}

// liveAgentForWorkspace returns the most recently active live agent session
// working in (or mounting) wsPath, or nil when no live session covers it.
func liveAgentForWorkspace(sessions []store.ObservedSession, wsPath string) *store.ObservedSession {
	wsCanon := canonicalPath(wsPath)
	if wsCanon == "" {
		return nil
	}
	matchesPath := func(p string) bool {
		if p == "" {
			return false
		}
		pCanon := canonicalPath(p)
		return pCanon != "" && (wsCanon == pCanon || isUnderDir(wsCanon, pCanon))
	}
	for i := range sessions {
		o := &sessions[i]
		if o.Liveness != store.LivenessActive && o.Liveness != store.LivenessLive {
			continue
		}
		if matchesPath(o.WorktreePath) || matchesPath(o.Focus) {
			return o
		}
		for _, m := range o.MountedWorkspaces {
			if matchesPath(m) {
				return o
			}
		}
	}
	return nil
}

func formatAgentSkipReason(sess *store.ObservedSession) string {
	tool := sess.Tool
	if tool == "" {
		tool = "agent"
	}
	if sess.ID != "" {
		return fmt.Sprintf("live %s session %s (%s)", tool, sess.ID, sess.Liveness)
	}
	return fmt.Sprintf("live %s session (%s)", tool, sess.Liveness)
}
