package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/virtru/wgo/internal/config"
	"github.com/virtru/wgo/internal/jj"
	"github.com/virtru/wgo/internal/rig"
	"github.com/virtru/wgo/internal/rigref"
	"github.com/virtru/wgo/internal/store"
)

var (
	doctorStrict bool
	doctorFix    bool
	doctorDryRun bool
)

var doctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "Check workspaces, main clones, rigs, and tracked state",
	Long: `Walk every discovered and tracked repository (deduplicated by main clone)
and report spec policy violations, stale working copies, stranded work on main
clones, drifted rigs, and stale entries in ~/.wgo/state.json.

By default doctor is strictly read-only (--ignore-working-copy) and never
snapshots dirty working copies or modifies repositories.

With --fix, it prunes deleted and migrates secondary-worktree entries in
~/.wgo/state.json (guarded against unmounted roots) and updates stale working
copies via 'jj workspace update-stale', skipping any workspace with a live
agent session and reporting any unsnapshotted edits preserved in a divergent
commit. Pass --fix --dry-run to preview planned fixes without modifying disk,
state, or jj operation logs.

Reports are written to stdout. With --strict, the command exits 1 if any
issues are found; otherwise it exits 0.`,
	RunE: runDoctor,
}

func init() {
	doctorCmd.Flags().BoolVar(&doctorStrict, "strict", false, "exit non-zero if any issues are found")
	doctorCmd.Flags().BoolVar(&doctorFix, "fix", false, "prune/migrate state.json entries and update stale jj workspaces (skips workspaces with live agent sessions)")
	doctorCmd.Flags().BoolVar(&doctorDryRun, "dry-run", false, "with --fix, preview planned remediations without mutating disk, state, or jj")
	rootCmd.AddCommand(doctorCmd)
}

type doctorFinding struct {
	Repo      string
	Workspace string
	Bookmark  string
	Issue     string
}

func runDoctor(_ *cobra.Command, _ []string) error {
	if doctorDryRun && !doctorFix {
		return fmt.Errorf("--dry-run requires --fix (plain `wgo doctor` is already read-only)")
	}
	if err := config.Init(); err != nil {
		return err
	}
	cfg := config.Get()
	if cfg == nil {
		cfg = &config.Config{}
	}

	s, err := store.New()
	if err != nil {
		return err
	}

	client := jj.NewCLI()
	if doctorFix {
		_, err := runDoctorFix(client, s, cfg, doctorFixOpts{
			DryRun:      doctorDryRun,
			AgentPolicy: agentPolicy(),
			Out:         os.Stdout,
		})
		if err != nil {
			return err
		}
		if doctorDryRun {
			return nil
		}
	}

	state, err := s.LoadState()
	if err != nil {
		return err
	}

	findings := collectDoctorFindings(client, state, cfg)

	for _, f := range findings {
		printFinding(f)
	}

	if len(findings) == 0 {
		fmt.Println("doctor: no issues found")
		return nil
	}
	fmt.Fprintf(os.Stderr, "\ndoctor: %d issue(s) found\n", len(findings))
	if doctorStrict {
		os.Exit(1)
	}
	return nil
}

// fixDoctorState safely prunes deleted entries and migrates secondary-worktree
// entries in ~/.wgo/state.json. It never modifies any repository on disk.
func fixDoctorState(client jj.Client, s store.Store, cfg *config.Config, out io.Writer) (pruned, migrated []StateRepoEntry, err error) {
	state, err := s.LoadState()
	if err != nil {
		return nil, nil, err
	}
	plan := planStateRepos(cfg, client, state)
	if !plan.HasFixes() {
		return nil, nil, nil
	}

	if err := s.MutateState(func(st *store.State) (bool, error) {
		pruned, migrated = plan.Apply(st)
		return len(pruned) > 0 || len(migrated) > 0, nil
	}); err != nil {
		return nil, nil, fmt.Errorf("failed to update state: %w", err)
	}

	if out != nil {
		for _, e := range pruned {
			fmt.Fprintf(out, "doctor: pruned stale state.json entry %s\n", e.Path)
		}
		for _, e := range migrated {
			fmt.Fprintf(out, "doctor: migrated state.json entry %s -> %s\n", e.Path, e.MainRoot)
		}
	}
	return pruned, migrated, nil
}

// collectDoctorFindings gathers all read-only findings across state.Repos,
// discovered repositories (deduplicated by MainWorkspaceRoot), and rigs.
func collectDoctorFindings(client jj.Client, state *store.State, cfg *config.Config) []doctorFinding {
	findings, _ := inspectDoctor(client, state, cfg, time.Now(), agentPolicy())
	return findings
}

// inspectDoctor performs a strictly read-only doctor pass, returning both
// human-readable findings and the corresponding safe fix plan.
func inspectDoctor(client jj.Client, state *store.State, cfg *config.Config, now time.Time, policy store.AgentPolicy) ([]doctorFinding, doctorFixPlan) {
	roClient := readOnlyJJ(client)
	repos, statePlan := collectDoctorRepos(cfg, roClient, state)

	var sessions []store.ObservedSession
	if state != nil {
		sessions = state.ObserveAgentSessions(now, policy)
	}

	plan := doctorFixPlan{StatePlan: statePlan}
	var findings []doctorFinding
	for _, e := range statePlan.Entries {
		switch e.Kind {
		case StateActionPrune:
			findings = append(findings, doctorFinding{
				Repo:  e.Path,
				Issue: "stale state.json entry (directory gone); run `wgo doctor --fix` to prune",
			})
		case StateActionMigrate:
			findings = append(findings, doctorFinding{
				Repo:  e.Path,
				Issue: fmt.Sprintf("secondary workspace tracked in state.json (main clone: %s); run `wgo doctor --fix` to migrate", e.MainRoot),
			})
		case StateActionUnmounted:
			findings = append(findings, doctorFinding{
				Repo:  e.Path,
				Issue: fmt.Sprintf("tracked path unavailable (root %s is not mounted or missing); mount it before pruning", e.Root),
			})
		case StateActionUnreadable:
			findings = append(findings, doctorFinding{
				Repo:  e.Path,
				Issue: fmt.Sprintf("could not inspect tracked path: %s", e.Detail),
			})
		case StateActionNotRepo:
			findings = append(findings, doctorFinding{
				Repo:  e.Path,
				Issue: "not a jj repository (missing .jj/)",
			})
		}
	}

	for _, repo := range repos {
		repoFindings, staleFixes := inspectRepo(roClient, state, cfg, repo, sessions)
		findings = append(findings, repoFindings...)
		plan.StaleWorkspaces = append(plan.StaleWorkspaces, staleFixes...)
	}
	findings = append(findings, checkRigs(roClient, cfg)...)
	return findings, plan
}

func checkRepo(client jj.Client, state *store.State, cfg *config.Config, repo string) []doctorFinding {
	findings, _ := inspectRepo(readOnlyJJ(client), state, cfg, repo, nil)
	return findings
}

func inspectRepo(roClient jj.Client, state *store.State, cfg *config.Config, repo string, sessions []store.ObservedSession) ([]doctorFinding, []staleWorkspaceFix) {
	workspaces, err := roClient.ListWorkspaces(repo)
	if err != nil {
		return []doctorFinding{{Repo: repo, Issue: fmt.Sprintf("listing workspaces failed: %s", jj.BriefError(err))}}, nil
	}

	staleChecker, hasStaleChecker := roClient.(jj.StaleChecker)
	headOp := ""
	if hasStaleChecker {
		headOp, _ = staleChecker.CurrentOpID(repo)
	}

	out := checkMainWorkspace(roClient, cfg, repo)
	var staleFixes []staleWorkspaceFix
	for _, ws := range workspaces {
		// A rig checkout is pinned to a released commit and carries no
		// bookmark, so the spec policy below has nothing to say about it — and
		// when someone does park a bookmark on the pinned commit, it would say
		// the wrong thing. checkRigs judges them against their manifest.
		if rigref.IsWorkspace(cfg.Rig.Dir, ws.Path, ws.Name) {
			continue
		}
		if reason, orphaned, oerr := jj.OrphanReason(ws); oerr != nil {
			out = append(out, doctorFinding{
				Repo: repo, Workspace: ws.Name,
				Issue: fmt.Sprintf("could not inspect workspace: %v", oerr),
			})
			continue
		} else if orphaned {
			out = append(out, doctorFinding{
				Repo: repo, Workspace: ws.Name,
				Issue: fmt.Sprintf("orphaned workspace (%s); run `wgo clean --worktrees` to forget it", reason),
			})
			continue
		}
		current, err := roClient.CurrentChange(ws.Path)
		if err != nil {
			out = append(out, doctorFinding{
				Repo: repo, Workspace: ws.Name,
				Issue: fmt.Sprintf("could not read current change: %s", jj.BriefError(err)),
			})
			continue
		}

		if hasStaleChecker {
			if st, serr := staleChecker.CheckWorkingCopyStale(ws.Path, current.CommitID, headOp); serr == nil && st.Stale {
				opNote := ""
				if st.OperationID != "" {
					opNote = fmt.Sprintf(" (not updated since operation %s)", st.OperationID[:min(12, len(st.OperationID))])
				}
				out = append(out, doctorFinding{
					Repo: repo, Workspace: ws.Name,
					Issue: fmt.Sprintf("working copy is stale%s; run `wgo doctor --fix` or `jj -R %s workspace update-stale`",
						opNote, ws.Path),
				})
				fix := staleWorkspaceFix{
					Repo:      repo,
					Workspace: ws.Name,
					Path:      ws.Path,
					ChangeID:  current.ChangeID,
					OpID:      st.OperationID,
				}
				if sess := liveAgentForWorkspace(sessions, ws.Path); sess != nil {
					fix.SkipReason = formatAgentSkipReason(sess)
				}
				staleFixes = append(staleFixes, fix)
			}
		}

		bookmark := firstBookmark(current.Bookmarks)
		if bookmark == "" {
			continue // anonymous working copy; nothing to enforce
		}
		if bookmarkExcluded(bookmark, cfg.Doctor.ExcludeBookmarks) {
			continue
		}
		out = append(out, checkBookmark(state, &cfg.Doctor, repo, ws, bookmark)...)
	}
	return out, staleFixes
}

// checkMainWorkspace reports two conditions specific to a repo's main clone,
// which wgo treats as the trunk checkout: work stranded on its @ (which belongs
// in a feature workspace, and which `wgo to` will warn about every time), and a
// redundant <worktrees_dir>/<trunk>/<repo> workspace left over from before
// `wgo to` routed trunk URLs to the clone itself.
//
// Read-only, like the rest of doctor: it names the fix rather than applying it,
// and runs via ReadOnly() so dirty main clones are never snapshotted.
func checkMainWorkspace(client jj.Client, cfg *config.Config, repo string) []doctorFinding {
	roClient := readOnlyJJ(client)
	main, err := roClient.MainWorkspaceRoot(repo)
	if err != nil || absResolved(main) != absResolved(repo) {
		// Not a main clone (or unreadable); neither check applies.
		return nil
	}

	var out []doctorFinding

	if p, ok, err := planPark(roClient, cfg, repo, parkOpts{}); err == nil && ok {
		out = append(out, doctorFinding{
			Repo: repo,
			Issue: fmt.Sprintf("work stranded on @ (%d change(s)); run `wgo park %s` to move it to %s",
				len(p.Work), repo, p.Dest),
		})
	}

	if trunk := localTrunkBookmark(roClient, repo); trunk != "" {
		if junk := redundantTrunkWorkspace(roClient, cfg, repo, trunk); junk != "" {
			out = append(out, doctorFinding{
				Repo:  repo,
				Issue: fmt.Sprintf("redundant trunk workspace duplicates this clone: %s", junk),
			})
		}
	}

	return out
}

// checkRigs reports rig checkouts that no longer sit on the commit their
// manifest pins.
//
// This is the failure a rig cannot survive quietly. The go.work still resolves,
// `go build` still succeeds and `wgo rig verify` still passes — it compares
// dependency *versions*, and a checkout moved off its pin keeps the version it
// was recorded with. The only thing that changed is that the source under the
// debugger is no longer the source that shipped, which is the entire point of
// the rig.
//
// Read-only, like the rest of doctor: it names `wgo rig sync` rather than
// running one, because restoring the pin discards whatever the user moved the
// checkout to.
// The jj surface is narrowed to rig.Pinned rather than jj.Client so this is
// testable against a fake without standing up nine workspaces.
func checkRigs(p rig.Pinned, cfg *config.Config) []doctorFinding {
	rigDir := strings.TrimSpace(cfg.Rig.Dir)
	if rigDir == "" {
		return nil
	}
	manifests, err := rig.List(rigDir)
	if err != nil {
		return []doctorFinding{{Repo: rigDir, Issue: fmt.Sprintf("listing rigs failed: %v", err)}}
	}

	var out []doctorFinding
	for _, m := range manifests {
		for _, cond := range rig.Inspect(p, m.Manifest, m.Root) {
			if cond.OK() {
				continue
			}
			out = append(out, doctorFinding{
				Repo:      m.Root,
				Workspace: cond.Checkout.Dir,
				Issue:     rigConditionIssue(cond),
			})
		}
	}
	return out
}

// rigConditionIssue turns a drifted checkout into a line that names the fix.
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

func checkBookmark(state *store.State, cfg *config.DoctorConfig, repo string, ws jj.Workspace, bookmark string) []doctorFinding {
	var out []doctorFinding
	ann := state.LookupAnnotation(repo, ws.Path, bookmark)

	if cfg.SpecRequired {
		if ann == nil || ann.SpecPath == "" {
			out = append(out, doctorFinding{
				Repo: repo, Workspace: ws.Name, Bookmark: bookmark,
				Issue: "spec_required: no spec recorded for this bookmark",
			})
			return out
		}
	}
	if ann != nil && ann.SpecPath != "" {
		specPath := ann.SpecPath
		if !filepath.IsAbs(specPath) {
			base := ws.Path
			if base == "" {
				base = repo
			}
			specPath = filepath.Join(base, specPath)
		}
		if _, statErr := os.Stat(specPath); statErr != nil {
			out = append(out, doctorFinding{
				Repo: repo, Workspace: ws.Name, Bookmark: bookmark,
				Issue: fmt.Sprintf("spec file not found: %s", ann.SpecPath),
			})
		}
	}
	return out
}

func firstBookmark(bookmarks []string) string {
	if len(bookmarks) == 0 {
		return ""
	}
	return bookmarks[0]
}

func bookmarkExcluded(name string, patterns []string) bool {
	for _, p := range patterns {
		if matched, _ := filepath.Match(p, name); matched {
			return true
		}
	}
	return false
}

func printFinding(f doctorFinding) {
	switch {
	case f.Bookmark != "":
		fmt.Printf("  %s [%s @ %s]\n    %s\n", f.Repo, f.Bookmark, f.Workspace, f.Issue)
	case f.Workspace != "":
		fmt.Printf("  %s [%s]\n    %s\n", f.Repo, f.Workspace, f.Issue)
	default:
		fmt.Printf("  %s\n    %s\n", f.Repo, f.Issue)
	}
}
