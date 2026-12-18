package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/bujo"
	"github.com/dmihalcik-virtru/wgo/internal/config"
	gh "github.com/dmihalcik-virtru/wgo/internal/github"
	"github.com/dmihalcik-virtru/wgo/internal/jira"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/plan"
	"github.com/dmihalcik-virtru/wgo/internal/spec"
	"github.com/dmihalcik-virtru/wgo/internal/store"
	"github.com/spf13/cobra"
)

var (
	addPriority        bool
	addRepos           []string
	addNoSpec          bool
	addSpecRepo        string
	addNoClaudeMD      bool
	addNoAgentsMD      bool
	addJira            bool
	addJiraProject     string
	addJiraType        string
	addRequireJira     bool
	addGitHub          bool
	addGitHubLabels    []string
	addGitHubMilestone string
)

// Seams for the twg-backed Jira calls made on the `wgo add` path, so the
// enrichment and preflight behaviour can be unit-tested without twg. Mirrors
// the jiraFetcherFn pattern in jirasource.go.
var (
	jiraGetIssue  = jira.GetIssue
	jiraCheckAuth = jira.CheckAuth
)

type repoSpec struct {
	owner string
	repo  string
}

func (r repoSpec) String() string { return r.owner + "/" + r.repo }

// repoSegmentRe matches one owner or repo path component. A leading dot is
// legal — ".github" is a real, common repo name — but a slash or colon is not,
// which is what keeps a whole URL from masquerading as an owner.
var repoSegmentRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func validRepoSegment(s string) bool {
	return s != "." && s != ".." && repoSegmentRe.MatchString(s)
}

// parseRepoSpecs normalises each -r value to owner/repo.
//
// A GitHub URL is accepted the same way `wgo to` accepts one, since pasting the
// URL you just copied from the browser is the obvious thing to try. Everything
// else must be exactly two well-formed segments. The validation matters as much
// as the URL support: splitting on the first slash and only checking for empty
// halves let "https://github.com/owner/repo" through as owner="https:", which
// produced a nonsense clone URL, an inited repo at mains/https:/..., and an
// error that named the eventual push instead of the bad flag.
func parseRepoSpecs(repos []string) ([]repoSpec, error) {
	specs := make([]repoSpec, 0, len(repos))
	for _, r := range repos {
		spec, err := parseRepoSpec(r)
		if err != nil {
			return nil, err
		}
		specs = append(specs, spec)
	}
	return specs, nil
}

func parseRepoSpec(r string) (repoSpec, error) {
	if isGitHubURL(r) {
		// ParseGitHubURL handles https:// (including /tree/... and /pull/N
		// tails) but not SCP-style git@host:owner/repo, so route those through
		// extractOwnerRepo instead.
		ownerRepo := ""
		if strings.HasPrefix(r, "git@") {
			ownerRepo = extractOwnerRepo(r)
		} else {
			parsed, err := gh.ParseGitHubURL(r)
			if err != nil {
				return repoSpec{}, fmt.Errorf("invalid repo %q: %w", r, err)
			}
			ownerRepo = parsed.Owner + "/" + parsed.Repo
		}
		owner, repo, ok := strings.Cut(ownerRepo, "/")
		if !ok || !validRepoSegment(owner) || !validRepoSegment(repo) {
			return repoSpec{}, invalidRepoErr(r)
		}
		return repoSpec{owner: owner, repo: repo}, nil
	}

	owner, repo, ok := strings.Cut(r, "/")
	if !ok || !validRepoSegment(owner) || !validRepoSegment(repo) {
		return repoSpec{}, invalidRepoErr(r)
	}
	return repoSpec{owner: owner, repo: repo}, nil
}

// invalidRepoErr explains a rejected -r value and, when an owner/repo is still
// recoverable from it, names the flag that would have worked.
func invalidRepoErr(r string) error {
	if ownerRepo := extractOwnerRepo(r); ownerRepo != "" {
		owner, rest, ok := strings.Cut(ownerRepo, "/")
		repo, _, _ := strings.Cut(rest, "/")
		if ok && validRepoSegment(owner) && validRepoSegment(repo) {
			return fmt.Errorf("invalid repo %q: expected owner/repo; did you mean -r %s/%s?", r, owner, repo)
		}
	}
	return fmt.Errorf("invalid repo %q: expected owner/repo", r)
}

var addCmd = &cobra.Command{
	Use:   "add [TICKET] <task description> [-r owner/repo]...",
	Short: "Add a task to the plan, optionally creating jj workspaces",
	Long: `Add a bullet journal task to the Tasks section of plan.md.

If the first argument is a Jira ticket ID or GitHub issue, also creates
jj workspaces for one or more repos, branching from the default branch:

  wgo add DSPX-2674 remove volume directive
  wgo add DSPX-2674 remove volume directive -r virtru/platform -r virtru/cli
  wgo add 42 improve test coverage
  wgo add '#42' improve test coverage
  wgo add owner/repo#42 improve test coverage
  wgo add gh-42 improve test coverage

For a GitHub issue, wgo fetches its title and body before creating a workspace,
then writes spec/gh-42.md with a link to the issue. The issue repository is
inferred from the current jj repo, or from the first -r when outside one.
Use --github with a description to create a new issue first. Optional
--github-labels and --github-milestone apply to newly created issues.

When run from inside a jj checkout, that repo is used by default.
Each repo gets a new bookmark and workspace at:
  <worktrees_dir>/<ticket-slug>/<repo>

The branches are pushed to origin. The shared root is printed to stdout
so you can cd into it:
  cd $(wgo add DSPX-2674 my task)

With 2+ repos, shared CLAUDE.md and AGENTS.md files are written at the shared
root to orient coding agents (Claude Code, Antigravity, Codex) across them.
Files that wgo did not generate are never overwritten; pass --no-claude-md or
--no-agents-md to skip generating them.

The scaffolded spec is enriched with the ticket's title, description, and
priority when twg is authenticated (twg login). Without it the spec
falls back to the description you passed, and a warning says so. Pass
--require-jira to make the fetch mandatory: the command then fails before any
repo is cloned rather than scaffolding an unenriched spec.

Plain task (no ticket):
  wgo add fix the login bug
  wgo add -p ship v2 release

Scratch workspace (no ticket, explicit -r): creates the same shared root and
workspaces, with a branch named from the description alone. Meant for
experiments and cross-repo repros that are not headed for a PR, so no spec is
scaffolded, Jira is never contacted, and nothing is pushed:
  wgo add repro token refresh race -r virtru/platform -r virtru/cli

Push a scratch branch later with jj git push --bookmark <branch> if it grows
into real work.`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if addGitHub && addJira {
			return fmt.Errorf("choose either --github or --jira")
		}
		if !addGitHub && (len(addGitHubLabels) > 0 || addGitHubMilestone != "") {
			return fmt.Errorf("--github-labels and --github-milestone require --github")
		}
		if addGitHub {
			return runAddWithGitHubCreate(joinArgs(args), addRepos, addPriority)
		}
		if addJira {
			if len(args) >= 1 && isJiraTicket(args[0]) {
				return fmt.Errorf("--jira creates a new ticket; pass a description, not an existing ticket key")
			}
			return runAddWithJiraCreate(joinArgs(args), addRepos, addPriority)
		}
		if ref, ok, err := parseGitHubIssueRef(args[0]); err != nil {
			return err
		} else if ok {
			return runAddWithGitHubIssue(ref, joinArgs(args[1:]), addRepos, addPriority)
		}
		if len(args) >= 1 && isJiraTicket(args[0]) {
			ticket := args[0]
			desc := joinArgs(args[1:])
			return addWithWorktree(ticket, desc, addRepos, addPriority)
		}
		// Without a ticket, only an explicit -r asks for workspaces: falling
		// back to the cwd repo here would turn every plain task added from
		// inside a checkout into a new workspace.
		if len(addRepos) > 0 {
			return addWithWorktree("", joinArgs(args), addRepos, addPriority)
		}
		return addTask(joinArgs(args), addPriority)
	},
}

func init() {
	rootCmd.AddCommand(addCmd)
	addCmd.Flags().BoolVarP(&addPriority, "priority", "p", false, "Mark as priority task")
	addCmd.Flags().StringArrayVarP(&addRepos, "repo", "r", nil, "owner/repo or GitHub URL to create workspace for (repeatable)")
	addCmd.Flags().BoolVar(&addNoSpec, "no-spec", false, "Skip spec scaffold commit")
	addCmd.Flags().StringVar(&addSpecRepo, "spec-repo", "", "owner/repo to write spec into (default: first -r repo)")
	addCmd.Flags().BoolVar(&addNoClaudeMD, "no-claude-md", false, "Skip generating the shared CLAUDE.md for multi-repo workspaces")
	addCmd.Flags().BoolVar(&addNoAgentsMD, "no-agents-md", false, "Skip generating the shared AGENTS.md for multi-repo workspaces")
	addCmd.Flags().BoolVar(&addJira, "jira", false, "Create a new Jira work item first, then proceed with the ticket")
	addCmd.Flags().StringVar(&addJiraProject, "jira-project", "", "Jira project key for new ticket (default: jira.default_project in config)")
	addCmd.Flags().StringVar(&addJiraType, "jira-type", "", "Jira issue type for new ticket (default: jira.default_type in config, e.g. \"Task\")")
	addCmd.Flags().BoolVar(&addRequireJira, "require-jira", false, "Fail before creating any worktrees if the Jira ticket cannot be fetched")
	addCmd.Flags().BoolVar(&addGitHub, "github", false, "Create a new GitHub issue first, then proceed with the ticket")
	addCmd.Flags().StringArrayVar(&addGitHubLabels, "github-labels", nil, "Label for a new GitHub issue (repeatable; requires --github)")
	addCmd.Flags().StringVar(&addGitHubMilestone, "github-milestone", "", "Milestone title or number for a new GitHub issue (requires --github)")
}

func joinArgs(args []string) string {
	return strings.Join(args, " ")
}

func addTask(text string, priority bool) error {
	s, err := store.New()
	if err != nil {
		return fmt.Errorf("failed to create store: %w", err)
	}

	if err := s.EnsureDir(); err != nil {
		return err
	}

	content, err := s.LoadPlan()
	if err != nil {
		return fmt.Errorf("failed to load plan: %w", err)
	}

	p, err := plan.Parse(content)
	if err != nil {
		return fmt.Errorf("failed to parse plan: %w", err)
	}

	bullet := bujo.BulletOpen
	if priority {
		bullet = bujo.BulletPriority
	}

	p.AddTask(bullet, text)

	if err := s.SavePlan(p.Render()); err != nil {
		return fmt.Errorf("failed to save plan: %w", err)
	}

	fmt.Fprintf(os.Stderr, "Added task: %s %s\n", string(bullet), text)
	return nil
}

// addWithWorktree creates a shared root holding one workspace per repo, all on
// a common branch, and records the task in the plan.
//
// An empty ticket makes it a scratch workspace: the branch is named from desc
// alone, and the steps that only make sense for tracked work — the Jira probe,
// the spec scaffold, and the pushes — are skipped.
func addWithWorktree(ticket, desc string, repos []string, priority bool) error {
	return addWithWorktreeSource(ticket, desc, repos, priority, nil)
}

func addWithWorktreeSource(ticket, desc string, repos []string, priority bool, githubIssue *gh.IssueDetails) error {
	scratch := ticket == ""
	if scratch && addRequireJira {
		return fmt.Errorf("--require-jira needs a ticket ID as the first argument")
	}
	skipSpec := addNoSpec || scratch
	if githubIssue != nil && addRequireJira {
		return fmt.Errorf("--require-jira only applies to Jira tickets")
	}

	if err := config.Init(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	cfg := config.Get()
	if cfg.Worktree.WorktreesDir == "" {
		return fmt.Errorf("worktree.worktrees_dir not configured; set it in ~/.wgo/config.toml")
	}

	jiraReady := false
	if githubIssue == nil {
		var err error
		jiraReady, err = jiraPreflight(ticket, skipSpec, addRequireJira, jiraCheckAuth)
		if err != nil {
			return err
		}
	}

	jjc := jj.NewCLI()

	// Resolve repos: default to current repo if none specified.
	if len(repos) == 0 {
		ownerRepo, err := detectCurrentJJRepo(jjc)
		if err != nil {
			return fmt.Errorf("not in a jj repo with a GitHub remote; pass -r owner/repo: %w", err)
		}
		repos = []string{ownerRepo}
	}

	// Validate and split owner/repo entries.
	specs, err := parseRepoSpecs(repos)
	if err != nil {
		return err
	}

	// Validate --spec-repo if provided (fail-fast before any worktree creation)
	specRepoIdx := 0
	if addSpecRepo != "" {
		found := false
		for i, sp := range specs {
			if sp.owner+"/"+sp.repo == addSpecRepo {
				specRepoIdx = i
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("--spec-repo %q is not in the -r list", addSpecRepo)
		}
	}

	// Build branch name and shared root dir name.
	branchName := slugTicketBranch(ticket, desc)
	if branchName == "" || strings.HasSuffix(branchName, "-") {
		return fmt.Errorf("could not generate valid branch name from ticket=%q desc=%q", ticket, desc)
	}
	sharedDirName := truncateSlug(branchName, 30)
	sharedRoot := filepath.Join(cfg.Worktree.WorktreesDir, sharedDirName)

	fmt.Fprintf(os.Stderr, "branch: %s\n", branchName)
	fmt.Fprintf(os.Stderr, "shared root: %s\n", sharedRoot)

	// For each repo: find/clone, fetch, create workspace, push.
	var specRepoPath string
	for i, spec := range specs {
		repoPath, err := findOrCloneRepo(jjc, cfg, spec.owner, spec.repo)
		if err != nil {
			return fmt.Errorf("repo %s/%s: %w", spec.owner, spec.repo, err)
		}

		if i == specRepoIdx {
			specRepoPath = repoPath
		}

		fmt.Fprintf(os.Stderr, "fetching %s/%s...\n", spec.owner, spec.repo)
		if err := jjc.GitFetch(repoPath, "", nil); err != nil {
			fmt.Fprintf(os.Stderr, "warning: fetch failed for %s/%s (using cached state): %v\n", spec.owner, spec.repo, err)
		}

		defaultBranch, err := defaultBranchFor(jjc, repoPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not detect default branch for %s/%s, assuming 'main': %v\n", spec.owner, spec.repo, err)
			defaultBranch = "main"
		}

		wtPath := filepath.Join(sharedRoot, spec.repo)
		if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", filepath.Dir(wtPath), err)
		}

		if enabled, err := jjc.EnsureColocated(repoPath); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not enable colocation for %s: %v\n", repoPath, err)
		} else if enabled {
			fmt.Fprintf(os.Stderr, "enabling colocation for %s...\n", repoPath)
		}

		// A commitless remote has no <defaultBranch>@origin to branch from, so
		// seed one before anything tries to resolve that revset.
		if err := ensureTrunk(jjc, repoPath, defaultBranch, spec.repo); err != nil {
			return fmt.Errorf("bootstrap %s in %s: %w", defaultBranch, spec.repo, err)
		}

		if err := ensureWorkspaceAndBookmark(jjc, repoPath, branchName, wtPath, defaultBranch+"@origin", spec.repo); err != nil {
			return err
		}

		if !scratch {
			fmt.Fprintf(os.Stderr, "pushing %s...\n", branchName)
			if _, err := jjc.GitPush(repoPath, jj.PushOpts{Bookmarks: []string{branchName}, AllowNew: true}); err != nil && !errors.Is(err, jj.ErrNothingToPush) {
				return fmt.Errorf("push %s: %w", spec.repo, err)
			}
		}

		fmt.Fprintf(os.Stderr, "created: %s\n", wtPath)
	}

	// Write and commit spec.
	specRel := filepath.Join("spec", ticket+".md")
	specWtPath := filepath.Join(sharedRoot, specs[specRepoIdx].repo)
	specAbs := filepath.Join(specWtPath, specRel)

	if !skipSpec {
		branches := make([]string, len(specs))
		for i, sp := range specs {
			branches[i] = sp.owner + "/" + sp.repo + ":" + branchName
		}
		specWritten := false
		if _, statErr := os.Stat(specAbs); os.IsNotExist(statErr) {
			// The preflight already explained why enrichment is unavailable;
			// don't make the user read the same warning twice.
			specTitle, specDesc, specPriority := desc, desc, ""
			issueURL := ""
			if githubIssue != nil {
				specTitle = githubIssue.Title
				if strings.TrimSpace(githubIssue.Body) != "" {
					specDesc = githubIssue.Body
				}
				issueURL = githubIssue.URL
			} else {
				var enriched bool
				specTitle, specDesc, specPriority, enriched = fetchJiraEnrichment(ticket, desc, jiraReady)
				if enriched {
					fmt.Fprintf(os.Stderr, "enriched spec from Jira: %s\n", ticket)
				} else if addRequireJira {
					return fmt.Errorf("--require-jira: could not fetch %s from Jira", ticket)
				}
			}

			data, err := spec.RenderTemplate(spec.TemplateData{
				Ticket:      ticket,
				Title:       specTitle,
				Description: specDesc,
				IssueURL:    issueURL,
				Authors:     []string{cfg.Author},
				Branches:    branches,
				Now:         time.Now(),
			})
			if err != nil {
				return fmt.Errorf("render spec template: %w", err)
			}
			if err := os.MkdirAll(filepath.Dir(specAbs), 0o755); err != nil {
				return fmt.Errorf("mkdir spec dir: %w", err)
			}
			if err := os.WriteFile(specAbs, data, 0o644); err != nil {
				return fmt.Errorf("write spec: %w", err)
			}
			if specPriority != "" {
				_ = spec.UpdateFrontmatter(specAbs, func(fm *spec.Frontmatter) error {
					fm.JiraPriority = specPriority
					return nil
				})
			}
			specWritten = true
		} else {
			fmt.Fprintf(os.Stderr, "spec already exists: %s (skipping)\n", specRel)
		}
		// Only run the commit dance when there is actually something uncommitted
		// to capture: either we just wrote the spec this run, or a prior run
		// wrote it but crashed before committing (dirty @). On a clean re-run the
		// spec is already committed and the bookmark already points at it, so
		// skipping here avoids re-describing @ and moving the bookmark onto a
		// fresh empty change.
		clean, _, _ := jjc.IsClean(specWtPath)
		if specWritten || !clean {
			// jj snapshots the spec file into the workspace's @ automatically;
			// describe it to give the change a message, capture its commit id,
			// then start a fresh empty change so the WC is clean. Bookmarks
			// don't auto-advance with `jj new`, so explicitly move the
			// branchName bookmark to the spec commit before pushing.
			msg := fmt.Sprintf("spec: scaffold for %s\n\n%s", ticket, desc)
			if err := jjc.Describe(specWtPath, msg); err != nil {
				return fmt.Errorf("describe spec change: %w", err)
			}
			specChange, err := jjc.CurrentChange(specWtPath)
			if err != nil {
				return fmt.Errorf("read spec change: %w", err)
			}
			if err := jjc.New(specWtPath, "", ""); err != nil {
				return fmt.Errorf("new change after spec: %w", err)
			}
			if err := jjc.BookmarkSet(specRepoPath, branchName, specChange.CommitID, false); err != nil {
				return fmt.Errorf("set bookmark %s to spec: %w", branchName, err)
			}
			if _, err := jjc.GitPush(specRepoPath, jj.PushOpts{Bookmarks: []string{branchName}, AllowNew: true}); err != nil && !errors.Is(err, jj.ErrNothingToPush) {
				return fmt.Errorf("push spec: %w", err)
			}
		}
	}

	// Onboard coding agents to the multi-repo workspace (see writeSharedClaudeMD / writeSharedAgentsMD).
	if !addNoClaudeMD || !addNoAgentsMD {
		discovered, derr := discoverSharedRepos(jjc, sharedRoot)
		if derr != nil {
			fmt.Fprintf(os.Stderr, "warning: could not scan workspace for shared agent docs: %v\n", derr)
		}
		req := sharedClaudeMD{
			Root:        sharedRoot,
			Ticket:      ticket,
			Description: desc,
			SpecRepoDir: specs[specRepoIdx].repo,
			Repos:       mergeRepoLabels(discovered, specs),
		}
		if !addNoClaudeMD {
			if err := writeSharedClaudeMD(req); err != nil {
				fmt.Fprintf(os.Stderr, "warning: could not write shared CLAUDE.md: %v\n", err)
			}
		}
		if !addNoAgentsMD {
			if err := writeSharedAgentsMD(req); err != nil {
				fmt.Fprintf(os.Stderr, "warning: could not write shared AGENTS.md: %v\n", err)
			}
		}
	}

	// Update plan.
	s, err := store.New()
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if err := s.EnsureDir(); err != nil {
		return fmt.Errorf("store ensure dir: %w", err)
	}
	content, err := s.LoadPlan()
	if err != nil {
		return fmt.Errorf("load plan: %w", err)
	}
	p, err := plan.Parse(content)
	if err != nil {
		return fmt.Errorf("parse plan: %w", err)
	}

	bullet := bujo.BulletOpen
	if priority {
		bullet = bujo.BulletPriority
	}
	taskText := strings.TrimSpace(ticket + " " + desc)
	p.AddTask(bullet, taskText)

	branchLabel := desc
	if !scratch {
		branchLabel = ticket + ": " + desc
	}
	for i, sp := range specs {
		relSpec := ""
		if i == specRepoIdx && !skipSpec {
			relSpec = specRel
		}
		p.AddBranch(sp.repo, branchName, branchLabel, relSpec)
	}

	if err := s.SavePlan(p.Render()); err != nil {
		return fmt.Errorf("save plan: %w", err)
	}

	// Update state annotation with spec path
	if !skipSpec {
		stateRepo := specRepoPath
		if mainRoot, err := resolveMainRepo(jjc, specRepoPath); err == nil {
			stateRepo = mainRoot
		}
		_ = s.MutateState(func(state *store.State) (bool, error) {
			state.SetSpec(stateRepo, branchName, specRel, "draft")
			return true, nil
		})
	}

	fmt.Fprintf(os.Stderr, "Added task: %s %s\n", string(bullet), taskText)
	if scratch {
		fmt.Fprintf(os.Stderr, "scratch branch %s is local only; push it with jj git push --bookmark %s\n", branchName, branchName)
	}
	fmt.Println(sharedRoot)
	return nil
}

// runAddWithJiraCreate creates a new Jira work item then proceeds with the
// full wgo add TICKET workflow using the returned ticket key.
func runAddWithJiraCreate(desc string, repos []string, priority bool) error {
	if err := config.Init(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	cfg := config.Get()

	// Resolve ownerRepo for rule matching: prefer first -r flag, fall back to cwd repo.
	ownerRepo := ""
	if len(repos) > 0 {
		ownerRepo = repos[0]
	} else {
		jjc := jj.NewCLI()
		if r, err := detectCurrentJJRepo(jjc); err == nil {
			ownerRepo = r
		}
	}
	cwd, _ := resolveCwd()
	project, issueType := cfg.Jira.ResolveProject(ownerRepo, cwd)

	// Explicit flags take priority over resolved values.
	if addJiraProject != "" {
		project = addJiraProject
	}
	if addJiraType != "" {
		issueType = addJiraType
	}

	if project == "" {
		return fmt.Errorf("missing Jira project key: pass --jira-project, set jira.default_project, or add a matching [[jira.project_rules]] entry in ~/.wgo/config.toml")
	}
	if issueType == "" {
		return fmt.Errorf("missing Jira issue type: pass --jira-type or set jira.default_type in ~/.wgo/config.toml")
	}

	ticket, err := jira.CreateIssue(project, desc, issueType, "")
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "created Jira ticket: %s\n", ticket)
	return addWithWorktree(ticket, desc, repos, priority)
}

// jiraPreflight probes Jira before addWithWorktree touches any repo, and
// reports whether enrichment is expected to work.
//
// Enrichment itself happens much later — after clones, workspaces, bookmarks,
// and pushes. Discovering twg is unusable at that point leaves behind a set of
// worktrees built around a spec that never got filled in, which is exactly the
// failure this check exists to prevent. Under require the command stops here,
// while the operation log is still untouched; otherwise it warns and continues,
// per wgo's graceful-degradation constraint.
//
// skipSpec short-circuits the probe: with --no-spec there is nothing to enrich,
// so paying for an twg round-trip would be waste.
func jiraPreflight(ticket string, skipSpec, require bool, check func() error) (bool, error) {
	if skipSpec {
		return false, nil
	}
	err := check()
	if err == nil {
		return true, nil
	}
	if require {
		return false, fmt.Errorf("--require-jira: cannot reach Jira for %s: %w", ticket, err)
	}
	fmt.Fprintf(os.Stderr, "warning: cannot reach Jira, spec for %s will use the description you passed: %v\n", ticket, err)
	return false, nil
}

// fetchJiraEnrichment tries to fetch spec enrichment data from Jira. It always
// returns usable values, degrading to (fallback, fallback, "") when the ticket
// cannot be read, but reports that degradation through enriched rather than
// leaving the caller to infer it from the returned strings — a Jira summary
// that happens to equal fallback is a success, not a failure.
//
// warn suppresses the stderr message when the caller has already reported the
// cause (see the preflight in addWithWorktree).
func fetchJiraEnrichment(ticket, fallback string, warn bool) (title, description, priority string, enriched bool) {
	issue, err := jiraGetIssue(ticket)
	if err != nil {
		if warn {
			fmt.Fprintf(os.Stderr, "warning: could not fetch %s from Jira, "+
				"scaffolding spec from the description you passed: %v\n", ticket, err)
		}
		return fallback, fallback, "", false
	}
	title = issue.Fields.Summary
	if title == "" {
		title = fallback
	}
	description = issue.Fields.DescriptionText()
	if description == "" {
		description = fallback
	}
	priority = issue.Fields.Priority.Name
	return title, description, priority, true
}

// ownerRepoFor resolves repoPath to "owner/repo" from its remotes, preferring
// "origin" and falling back to the remaining remotes in name order. Name order,
// not map order, so repeated runs against the same repo agree with each other.
func ownerRepoFor(jjc repoDiscoveryClient, repoPath string) (string, error) {
	remotes, err := jjc.RemoteURLs(repoPath)
	if err != nil {
		return "", fmt.Errorf("read remotes for %s: %w", repoPath, err)
	}
	if ownerRepo := extractOwnerRepo(remotes["origin"]); ownerRepo != "" {
		return ownerRepo, nil
	}

	names := make([]string, 0, len(remotes))
	for name := range remotes {
		if name != "origin" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if ownerRepo := extractOwnerRepo(remotes[name]); ownerRepo != "" {
			return ownerRepo, nil
		}
	}
	return "", fmt.Errorf("no remote in %s resolves to owner/repo", repoPath)
}

// detectCurrentJJRepo returns "owner/repo" for the jj repo containing the cwd.
func detectCurrentJJRepo(jjc jj.Client) (string, error) {
	cwd, err := resolveCwd()
	if err != nil {
		return "", err
	}
	root, err := jjc.Root(cwd)
	if err != nil {
		return "", fmt.Errorf("jj root: %w", err)
	}
	return ownerRepoFor(jjc, root)
}

// workspaceBookmarkClient is the narrow slice of jj.Client that
// ensureWorkspaceAndBookmark needs. Keeping it small makes the idempotency
// logic easy to unit-test with a fake. jj.Client satisfies it.
type workspaceBookmarkClient interface {
	ListWorkspaces(repo string) ([]jj.Workspace, error)
	WorkspaceAdd(repo, dest string, opts jj.WorkspaceAddOpts) error
	BookmarkList(repo string, opts jj.BookmarkListOpts) ([]jj.Bookmark, error)
	BookmarkCreate(repo, name, revset string) error
}

// ensureWorkspaceAndBookmark creates the workspace and bookmark for branchName
// in repoPath, basing both at startPoint (a full revset, e.g. "main@origin" or
// the name of a stack parent). It is idempotent: if a prior (possibly failed)
// run already registered the workspace or bookmark, the corresponding step is
// skipped so the command can be safely re-run. An existing bookmark is left
// where it points — it may already carry commits — rather than being reset.
// repoLabel is used only for error messages.
//
// Callers basing work on trunk must call ensureTrunk first: startPoint has to
// resolve, and on a commitless remote "<defaultBranch>@origin" does not.
func ensureWorkspaceAndBookmark(jjc workspaceBookmarkClient, repoPath, branchName, wtPath, startPoint, repoLabel string) error {
	wss, _ := jjc.ListWorkspaces(repoPath)
	if slices.ContainsFunc(wss, func(w jj.Workspace) bool { return w.Name == branchName }) {
		fmt.Fprintf(os.Stderr, "workspace %s exists, skipping\n", branchName)
	} else {
		fmt.Fprintf(os.Stderr, "creating workspace %s...\n", wtPath)
		if err := jjc.WorkspaceAdd(repoPath, wtPath, jj.WorkspaceAddOpts{Name: branchName, Revset: startPoint}); err != nil {
			return fmt.Errorf("workspace add %s: %w", repoLabel, err)
		}
	}

	bms, _ := jjc.BookmarkList(repoPath, jj.BookmarkListOpts{Local: true})
	if slices.ContainsFunc(bms, func(b jj.Bookmark) bool { return b.Name == branchName }) {
		fmt.Fprintf(os.Stderr, "bookmark %s exists, skipping\n", branchName)
	} else if err := jjc.BookmarkCreate(repoPath, branchName, startPoint); err != nil {
		return fmt.Errorf("create bookmark %s: %w", branchName, err)
	}
	return nil
}

// remoteBookmarkRevset builds a revset matching exactly <branch>@<remote>.
// Unlike the bare "<branch>@<remote>" symbol, which errors with "Revision
// doesn't exist" when the bookmark is absent, this yields the empty set — so
// callers can distinguish "no such bookmark" from a genuine jj failure. It also
// quotes names containing "/" safely, and mirrors jj's own definition of
// trunk().
func remoteBookmarkRevset(branch, remote string) string {
	return fmt.Sprintf("remote_bookmarks(exact:%q, exact:%q)", branch, remote)
}

// trunkClient is the narrow slice of jj.Client that ensureTrunk needs. Keeping
// it small makes the bootstrap sequence easy to unit-test with a fake.
// jj.Client satisfies it.
type trunkClient interface {
	CountRevset(repo, revset string) (int, error)
	IsClean(workspacePath string) (bool, []string, error)
	Describe(workspacePath, msg string) error
	CurrentChange(workspacePath string) (jj.Change, error)
	New(workspacePath, revset, msg string) error
	BookmarkSet(repo, name, revset string, allowBackwards bool) error
	GitPush(repo string, opts jj.PushOpts) (jj.PushResult, error)
}

// trunkBootstrapMessage is the description given to the commit ensureTrunk
// authors when it seeds an empty remote.
const trunkBootstrapMessage = "chore: initialize repository"

// ensureTrunk guarantees that <defaultBranch>@origin exists so callers can use
// it as a start point. It is a no-op for any repo that already has commits.
//
// A brand-new GitHub repo has no refs at all, yet the API still reports a
// default_branch — so defaultBranchFor happily returns "main" for a repo where
// main@origin cannot resolve. Rather than fail there, seed the remote with an
// initial commit on defaultBranch and push it. That also stops GitHub from
// retargeting default_branch to the first feature branch pushed, which would
// leave the repo with no trunk to open PRs against.
func ensureTrunk(jjc trunkClient, repoPath, defaultBranch, repoLabel string) error {
	n, err := jjc.CountRevset(repoPath, remoteBookmarkRevset(defaultBranch, "origin"))
	if err != nil {
		// The probe itself misbehaved. Say nothing and let the caller's normal
		// path run, so jj's own diagnostic surfaces instead of being masked by
		// an unexpected bootstrap.
		return nil
	}
	if n > 0 {
		return nil
	}

	// Never describe a working copy that has user edits in it.
	if clean, _, err := jjc.IsClean(repoPath); err == nil && !clean {
		return fmt.Errorf("%s has no commits on %s, but its working copy at %s is dirty; "+
			"commit or `jj abandon` there first, then re-run",
			repoLabel, defaultBranch, repoPath)
	}

	fmt.Fprintf(os.Stderr, "%s has no commits; creating initial commit on %s...\n", repoLabel, defaultBranch)

	// @ in a freshly cloned or inited empty repo is an undescribed change whose
	// only parent is root(), so describing it produces exactly an initial
	// commit. Its tree is empty; git and GitHub both accept that.
	if err := jjc.Describe(repoPath, trunkBootstrapMessage); err != nil {
		return fmt.Errorf("describe initial commit: %w", err)
	}
	initial, err := jjc.CurrentChange(repoPath)
	if err != nil {
		return fmt.Errorf("read initial commit: %w", err)
	}
	// Start a fresh change so the working copy is left clean.
	if err := jjc.New(repoPath, "", ""); err != nil {
		return fmt.Errorf("new change after initial commit: %w", err)
	}
	// `jj bookmark set` creates the bookmark when it does not exist yet.
	if err := jjc.BookmarkSet(repoPath, defaultBranch, initial.CommitID, false); err != nil {
		return fmt.Errorf("set bookmark %s: %w", defaultBranch, err)
	}
	if _, err := jjc.GitPush(repoPath, jj.PushOpts{
		Bookmarks: []string{defaultBranch},
		AllowNew:  true,
	}); err != nil && !errors.Is(err, jj.ErrNothingToPush) {
		return fmt.Errorf("push %s: %w; the initial commit exists locally in %s, "+
			"so `jj -R %s git push --bookmark %s` will retry it",
			defaultBranch, err, repoPath, repoPath, defaultBranch)
	}
	return nil
}

// defaultBranchFor returns the default branch of the GitHub repo backing
// repoPath, resolving owner/repo from its remotes and asking the GitHub API.
func defaultBranchFor(jjc jj.Client, repoPath string) (string, error) {
	ownerRepo, err := ownerRepoFor(jjc, repoPath)
	if err != nil {
		return "", err
	}
	owner, repo, ok := strings.Cut(ownerRepo, "/")
	if !ok {
		return "", fmt.Errorf("unexpected owner/repo %q", ownerRepo)
	}
	return gh.RepoDefaultBranch(owner, repo)
}

var jiraRe = regexp.MustCompile(`^[A-Z]+-\d+$`)

func isJiraTicket(s string) bool { return jiraRe.MatchString(s) }

// slugTicketBranch builds "TICKET-slug-of-description" capped at 60 chars, or
// just the description slug when ticket is "".
func slugTicketBranch(ticket, desc string) string {
	if desc == "" {
		return ticket
	}
	full := gh.SanitizeBranch(strings.ToLower(desc))
	if ticket != "" {
		full = ticket + "-" + full
	}
	if len(full) > 60 {
		full = full[:60]
		full = strings.TrimRight(full, "-")
	}
	return full
}

// truncateSlug trims s to maxLen characters, cutting at the last dash boundary.
func truncateSlug(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	cut := s[:maxLen]
	if idx := strings.LastIndex(cut, "-"); idx > 0 {
		cut = cut[:idx]
	}
	return strings.TrimRight(cut, "-")
}
