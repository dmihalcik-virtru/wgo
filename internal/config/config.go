// Package config provides configuration management for wgo.
package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"
)

// Config represents the wgo configuration.
type Config struct {
	Author    string          `mapstructure:"author"`
	Discovery DiscoveryConfig `mapstructure:"discovery"`
	Worktree  WorktreeConfig  `mapstructure:"worktree"`
	UI        UIConfig        `mapstructure:"ui"`
	Status    StatusConfig    `mapstructure:"status"`
	Doctor    DoctorConfig    `mapstructure:"doctor"`
	Pair      PairConfig      `mapstructure:"pair"`
	Jira      JiraConfig      `mapstructure:"jira"`
	Cache     CacheConfig     `mapstructure:"cache"`
	Sync      SyncConfig      `mapstructure:"sync"`
	Rig       RigConfig       `mapstructure:"rig"`
	Dash      DashConfig      `mapstructure:"dash"`
	PR        PRConfig        `mapstructure:"pr"`
	Review    ReviewConfig    `mapstructure:"review"`
}

// ReviewConfig is [review], controlling `wgo review` collection, slicing, and
// graph rendering.
type ReviewConfig struct {
	// BotLogins are case-insensitive regexes of logins treated as bots or
	// automation. Unset (nil) uses review.DefaultBotLogins; setting it
	// replaces the built-in list.
	BotLogins []string `mapstructure:"bot_logins"`
	// ExtraBotLogins are case-insensitive regexes appended to the active
	// bot list (useful for org-specific service accounts without repeating
	// the default patterns).
	ExtraBotLogins []string `mapstructure:"extra_bot_logins"`
	// JiraProjects are extra Jira project keys recognized in PR titles,
	// branches, bodies, and commits during `wgo review collect`.
	JiraProjects []string `mapstructure:"jira_projects"`
}

// PRConfig is [pr].
type PRConfig struct {
	Triage PRTriageConfig `mapstructure:"triage"`
}

// PRTriageConfig is [pr.triage], the buckets of wgo pr triage (gh-133).
type PRTriageConfig struct {
	// BotLogins are case-insensitive regexes of logins whose reviews are
	// not human activity. Unset means dash.DefaultBotLogins.
	BotLogins []string `mapstructure:"bot_logins"`
	// Rules sort PRs into buckets, the first match winning; the last has no
	// match and catches the rest. Unset means dash.DefaultTriageRules; an
	// empty list is an error.
	Rules []PRTriageRule `mapstructure:"rules"`
}

// PRTriageRule is one [[pr.triage.rules]] entry: a bucket, an optional
// note, and a dash query over PR fields (empty matches every PR, and only
// the last rule may leave it empty).
type PRTriageRule struct {
	Bucket string `mapstructure:"bucket"`
	Note   string `mapstructure:"note"`
	Match  string `mapstructure:"match"`
}

// DashConfig controls `wgo dash`, the local live dashboard, and the
// launchers its browser actions use. Zero values mean the built-in default;
// --port and --days override port and days. wgo dash rejects an
// out-of-range port, days or refresh_seconds rather than adjusting it.
type DashConfig struct {
	// Port is the loopback port to serve on (cmd.DefaultDashPort when zero).
	Port int `mapstructure:"port"`
	// Terminal selects the Open tab launcher: empty (use terminal_command if
	// set, else copyable cd) or "command" (requires terminal_command).
	Terminal string `mapstructure:"terminal"`
	// TerminalCommand is the argv for launching a terminal. An element that
	// is exactly {workspace} is replaced by the workspace directory; no shell
	// is involved.
	TerminalCommand []string `mapstructure:"terminal_command"`
	// Resume names the agent tool the Resume action prepares for the workspace:
	// "claude" (claude --continue), "codex" (codex resume --last), or
	// "opencode" (opencode --continue, or -s for a selected session). Empty
	// hides Resume.
	Resume string `mapstructure:"resume"`
	// Editor is an editor executable preferred over code for the
	// Editor, Plan and Spec actions.
	Editor string `mapstructure:"editor"`
	// RefreshSeconds is the background re-collection interval, between
	// dash.MinRefreshInterval and dash.MaxRefreshInterval
	// (dash.DefaultRefreshInterval when zero).
	RefreshSeconds int `mapstructure:"refresh_seconds"`
	// Days is the activity window of the small multiples, 1 to 366
	// (dash.DefaultDays when zero).
	Days int `mapstructure:"days"`
	// People are the people whose PRs and tickets the dash follows, from
	// [[dash.people]]. When empty, the dash follows [pair]'s teammate. The
	// authenticated user is always added once their GitHub login is known
	// (gh-97 caches it).
	People []DashPerson `mapstructure:"people"`
	// InventoryTTLSeconds is how long the PR inventory's open sets
	// (open-authored, review-requested) stay fresh, 60 to 86400 (300 when
	// zero). closed-recent, which changes only when a PR merges or closes,
	// stays fresh six times as long: 1800 by default.
	InventoryTTLSeconds int `mapstructure:"inventory_ttl_seconds"`
	// TicketPrefixes are the Jira project keys whose ticket IDs count when
	// found in PR titles and bodies, so SHA-256 or UTF-8 never read as
	// tickets. When empty, [jira]'s project, default_project and
	// project_rules projects are used. Local bookmarks' ticket prefixes
	// always count.
	TicketPrefixes []string `mapstructure:"ticket_prefixes"`
	// Filters maps saved filter names to query expressions (gh-100); an
	// entry overrides a built-in of the same name. Names are read
	// lowercased. It is decoded loosely — a dotted name arrives as a nested
	// table, and a value may not be a string — so a bad entry hides that
	// filter (dash.MergeConfigFilters says why) instead of breaking every
	// command.
	Filters map[string]any `mapstructure:"filters"`
	// Facts are the thresholds of the derived attention facts (gh-99), from
	// [dash.facts].
	Facts DashFactsConfig `mapstructure:"facts"`
	// Facets are the query fields the live page's facet panel lists, in
	// order (gh-102); empty means the built-in order. A name that is not a
	// field is reported and left out (dash.ResolveFacets), never fatal.
	Facets []string `mapstructure:"facets"`
}

// DashPerson is one [[dash.people]] entry.
type DashPerson struct {
	// GitHub is the person's GitHub login. Required.
	GitHub string `mapstructure:"github"`
	// Jira is a Jira account ID, email or currentUser(). Optional.
	Jira string `mapstructure:"jira"`
	// Name is a display name. Optional.
	Name string `mapstructure:"name"`
}

// DashFactsConfig is [dash.facts]. Each key is a pointer so that an unset
// key (its default) differs from an explicit zero, which wgo dash rejects
// along with any other out-of-range value.
type DashFactsConfig struct {
	// StaleDays is how long an open PR, or the code linked to an
	// in-progress ticket, may go without an update before it is stale.
	StaleDays *int `mapstructure:"stale_days"`
	// SystemicRatio is the share of a repository's open PRs, among those
	// that ran a check, on which it must fail to count as failing
	// everywhere; SystemicMinPRs is how many open PRs it must have run on.
	SystemicRatio  *float64 `mapstructure:"systemic_ratio"`
	SystemicMinPRs *int     `mapstructure:"systemic_min_prs"`
}

// githubLoginRe matches a GitHub login: letters, digits and hyphens, plus the
// underscore of Enterprise Managed User logins ("mona_octo"). Its length limit
// is generous because managed logins append a suffix to the 39-character
// handle. It rejects the usual mistakes: "@alice", an email, a team, a URL.
var githubLoginRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

// ValidatePeople checks [[dash.people]]: every entry needs a well-formed
// GitHub login, and no login may repeat (logins are case-insensitive). The error names the
// entry and says how to fix it.
func (c DashConfig) ValidatePeople() error {
	seen := map[string]int{}
	for i, p := range c.People {
		n := i + 1
		switch {
		case strings.TrimSpace(p.GitHub) == "":
			return fmt.Errorf("[[dash.people]] entry %d in ~/.wgo/config.toml has no github login; fix it by adding github = \"<login>\", or remove the entry", n)
		case !githubLoginRe.MatchString(p.GitHub):
			return fmt.Errorf("[[dash.people]] entry %d in ~/.wgo/config.toml has github = %q, which is not a GitHub login; fix it to the bare login, such as github = %q", n, p.GitHub, SuggestLogin(p.GitHub))
		}
		key := strings.ToLower(p.GitHub)
		if first, dup := seen[key]; dup {
			return fmt.Errorf("[[dash.people]] entries %d and %d in ~/.wgo/config.toml both have github = %q; fix it by removing one", first, n, p.GitHub)
		}
		seen[key] = n
	}
	return nil
}

// IsGitHubLogin reports whether s is a bare GitHub login.
func IsGitHubLogin(s string) bool { return githubLoginRe.MatchString(s) }

// SuggestLogin guesses the login meant by an invalid GitHub login: without
// surrounding spaces, a leading @, an email domain, or a URL prefix. A team
// names a group, not a person, so no login is guessed from its slug.
func SuggestLogin(s string) string {
	if isTeamForm(s) {
		return "<login>"
	}
	s = strings.TrimPrefix(strings.TrimSpace(s), "@")
	if i := strings.IndexByte(s, '@'); i > 0 {
		s = s[:i]
	}
	if i := strings.LastIndexAny(s, "/:"); i >= 0 {
		s = s[i+1:]
	}
	if !githubLoginRe.MatchString(s) {
		return "<login>"
	}
	return s
}

// isTeamForm reports whether s names a team: "team:<slug>", "@org/<slug>" or
// "org/<slug>", or a GitHub /teams/ URL. Profile URLs are not team forms.
func isTeamForm(s string) bool {
	s = strings.TrimPrefix(strings.TrimSpace(s), "@")
	if strings.HasPrefix(s, "team:") || strings.Contains(s, "/teams/") {
		return true
	}
	return strings.Contains(s, "/") && !strings.Contains(s, "://") && !strings.HasPrefix(s, "github.com/")
}

// RigConfig controls `wgo rig`, which materialises one pinned checkout per
// module of a Go build list and ties them together with a go.work.
//
// Rigs are a third layout alongside mains_dir and worktrees_dir: pinned rather
// than branch-tracking, disposable, and deliberately holding several checkouts
// of the same repository at once. Every other wgo command treats Dir as
// off-limits, so rigs never pollute `wgo ls`, `wgo status` or `wgo clean`.
type RigConfig struct {
	// Dir is the root under which rigs are created.
	Dir string `mapstructure:"dir"`
	// OrgPrefixes limits which module paths get a source checkout; everything
	// else is left to the module cache. Required: an empty list would admit no
	// dependency at all, so `wgo rig new` rejects it rather than building a rig
	// holding nothing but the primary module. Override per-run with --org.
	OrgPrefixes []string `mapstructure:"org_prefixes"`
	// Sparse checks out only each module's own subdirectory. On by default:
	// a monorepo checked out in full, once per pinned module, costs gigabytes
	// and as many editor indexes.
	Sparse bool `mapstructure:"sparse"`
	// VerifyOnNew runs drift detection immediately after creating a rig.
	VerifyOnNew bool `mapstructure:"verify_on_new"`
	// Freeze pins drifted third-party versions back to the baseline
	// automatically. Off by default: forcing a version down can break a
	// member module, so it is a decision worth making explicitly.
	Freeze bool `mapstructure:"freeze"`
}

// SyncConfig controls `wgo sync`: whether it opens PRs for un-PR'd bookmarks
// and how it publishes stack topology to GitHub.
type SyncConfig struct {
	// CreatePRs causes sync to open draft PRs for bookmarked changes that lack
	// one, basing each on the nearest ancestor with a PR (else the default base).
	CreatePRs bool `mapstructure:"create_prs"`
	// GHStack selects how stack topology is published: "auto" uses GitHub's
	// native Stack (via `gh stack link`) whenever it is available and falls back
	// to the wgo-stack marker otherwise; "off" always uses the marker; "on"
	// requires native linking and errors when `gh stack` is unavailable.
	GHStack string `mapstructure:"gh_stack"` // "auto" | "on" | "off"
}

// GHStackMode returns the configured gh_stack mode, defaulting to "auto".
func (s SyncConfig) GHStackMode() string {
	if s.GHStack == "" {
		return "auto"
	}
	return s.GHStack
}

// CacheConfig controls the cross-invocation on-disk caches under ~/.wgo/cache.
type CacheConfig struct {
	// PRTTL is how long (in seconds) a cached PR entry is considered fresh
	// before wgo statusline triggers a background refresh.
	PRTTL int `mapstructure:"pr_ttl"`
	// JiraTTL is how long (in seconds) a cached Jira ticket status is considered
	// fresh before a background refresh. Jira status changes slowly, so this
	// defaults higher than PRTTL (600s = 10m).
	JiraTTL int `mapstructure:"jira_ttl"`
}

// JiraProjectRule maps a repo glob and/or CWD path substring to a Jira project.
// A rule matches when its repo glob matches owner/repo OR its path substring
// appears in the current working directory (either condition is sufficient).
type JiraProjectRule struct {
	Repo    string `mapstructure:"repo"` // filepath.Match glob vs "owner/repo"
	Path    string `mapstructure:"path"` // strings.Contains vs CWD
	Project string `mapstructure:"project"`
	Type    string `mapstructure:"type"` // optional issue-type override
}

// JiraConfig holds optional Jira integration settings.
// twg handles authentication; these fields are informational only except where noted.
type JiraConfig struct {
	Project        string            `mapstructure:"project"`         // informational project key
	DefaultProject string            `mapstructure:"default_project"` // used by: wgo add --jira
	DefaultType    string            `mapstructure:"default_type"`    // used by: wgo add --jira (e.g. "Task")
	ProjectRules   []JiraProjectRule `mapstructure:"project_rules"`   // ordered; first match wins
	Board          int               `mapstructure:"board"`           // default board id for: wgo dash
	PlanningLimit  int               `mapstructure:"planning_limit"`  // wgo dash planning search, 1..500 (default 500)
	Site           string            `mapstructure:"site"`            // Jira host; auto-detected from twg when empty
	// Fields maps the site-specific fields wgo dash reads ([jira.fields]).
	Fields JiraFieldsConfig `mapstructure:"fields"`
}

// JiraFieldsConfig is [jira.fields]: this Jira site's IDs for the custom
// fields wgo dash reads, such as "customfield_10016". Each overrides
// discovery; "none" says the site has no such field, which silences the
// diagnostic about it. twg field update-metadata discovers these IDs from
// a ticket when one is available; configured IDs take precedence.
type JiraFieldsConfig struct {
	StoryPoints string `mapstructure:"story_points"`
	Sprint      string `mapstructure:"sprint"`
	Team        string `mapstructure:"team"`
	// EpicLink is the legacy epic link. Tickets that report their epic as
	// parent, as Jira Cloud does, do not need it.
	EpicLink string `mapstructure:"epic_link"`
}

// ResolveProject returns the Jira project key and issue type for the given repo
// and working directory. Rules are evaluated in declaration order; a rule matches
// when its repo glob matches ownerRepo OR its path substring appears in cwd.
// Falls back to DefaultProject / DefaultType when no rule matches.
func (c *JiraConfig) ResolveProject(ownerRepo, cwd string) (project, issueType string) {
	for _, rule := range c.ProjectRules {
		if rule.Project == "" {
			continue
		}
		repoMatch := rule.Repo != "" && globMatch(rule.Repo, ownerRepo)
		pathMatch := rule.Path != "" && strings.Contains(cwd, rule.Path)
		if repoMatch || pathMatch {
			t := rule.Type
			if t == "" {
				t = c.DefaultType
			}
			return rule.Project, t
		}
	}
	return c.DefaultProject, c.DefaultType
}

// globMatch wraps filepath.Match, treating pattern errors as non-matches with a warning.
func globMatch(pattern, s string) bool {
	matched, err := filepath.Match(pattern, s)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: jira project_rule has invalid repo pattern %q: %v\n", pattern, err)
		return false
	}
	return matched
}

// PairConfig holds configuration for a single pairing teammate.
// teammate should be the teammate's GitHub handle; it is used both for
// gh API calls and for matching spec frontmatter authors:.
type PairConfig struct {
	Teammate      string `mapstructure:"teammate"`
	TeammateJira  string `mapstructure:"teammate_jira"`
	DisplayName   string `mapstructure:"display_name"`
	TeammateEmail string `mapstructure:"teammate_email"`
}

// HasPair reports whether a teammate is configured.
func (c *Config) HasPair() bool { return c.Pair.Teammate != "" }

// PairDisplayName returns the display name for the teammate, falling back to
// the GitHub handle if display_name is not set.
func (c *Config) PairDisplayName() string {
	if c.Pair.DisplayName != "" {
		return c.Pair.DisplayName
	}
	return c.Pair.Teammate
}

// DoctorConfig contains settings for the active `wgo doctor` check that
// replaced the previous passive git-hook spec enforcement.
type DoctorConfig struct {
	// ExcludeBookmarks names bookmarks (glob patterns) that are exempt from
	// spec enforcement, typically default branches.
	ExcludeBookmarks []string `mapstructure:"exclude_bookmarks"`
	// SpecRequired causes `wgo doctor` to warn (or fail with --strict) on
	// workspaces whose current bookmark has no recorded spec file.
	SpecRequired bool `mapstructure:"spec_required"`
}

// StatusConfig contains status dashboard configuration.
type StatusConfig struct {
	DefaultSort     string `mapstructure:"default_sort"`
	StaleDays       int    `mapstructure:"stale_days"`
	RefreshInterval int    `mapstructure:"refresh_interval"`
	ShowSpecColumn  bool   `mapstructure:"show_spec_column"`
}

// DiscoveryConfig contains directory discovery configuration.
type DiscoveryConfig struct {
	BaseDirs        []string `mapstructure:"base_dirs"`
	ScanDepth       int      `mapstructure:"scan_depth"`
	ExcludePatterns []string `mapstructure:"exclude_patterns"`
}

// WorktreeConfig contains paths for clone and worktree roots.
type WorktreeConfig struct {
	MainsDir     string `mapstructure:"mains_dir"`
	WorktreesDir string `mapstructure:"worktrees_dir"`
}

// UIConfig contains UI-related configuration.
type UIConfig struct {
	Icons     bool `mapstructure:"icons"`
	TildeHome bool `mapstructure:"tilde_home"`
}

var (
	configFile string
	cfg        *Config

	// warnOut receives warnings about the config file, such as unknown keys.
	warnOut io.Writer = os.Stderr
	// warned holds the warnings already printed, so a command that calls
	// Init more than once warns only once.
	warned = map[string]bool{}
)

// Init initializes the configuration. Each call reads ~/.wgo/config.toml
// afresh, creating it from the default template when it is missing.
//
// A file that fails to parse or decode is an error naming the file and the
// offending keys. Get then returns the built-in defaults, never a partly
// decoded config, so callers that treat config as best-effort stay coherent.
// Unknown keys are not an error: each is reported once on stderr and ignored.
func Init() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}

	wgoDir := filepath.Join(home, ".wgo")
	configFile = filepath.Join(wgoDir, "config.toml")

	// Ensure directory exists
	if err := os.MkdirAll(wgoDir, 0o755); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	// Create default config file
	if _, err := os.Stat(configFile); errors.Is(err, fs.ErrNotExist) {
		if err := createDefaultConfig(configFile); err != nil {
			return fmt.Errorf("failed to create default config: %w", err)
		}
	}

	v := newViper()
	v.SetConfigFile(configFile)
	v.SetConfigType("toml")
	if err := v.ReadInConfig(); err != nil {
		cfg = defaultConfig()
		return fmt.Errorf("failed to read %s: %w; fix the TOML syntax, or move the file aside to regenerate the default", configFile, err)
	}

	decoded, unused, err := decode(v)
	if err != nil {
		cfg = defaultConfig()
		return fmt.Errorf("invalid %s: %s; fix the value, or remove the key to use its default", configFile, decodeErrorText(err))
	}
	cfg = decoded
	for _, key := range unused {
		if retired(key) {
			continue
		}
		warnf("warning: %s: unknown key %q is ignored; check its spelling or remove it\n", configFile, key)
	}

	return nil
}

// retiredSections are sections older default templates wrote that wgo no
// longer reads. Their keys are ignored without a warning: the user never
// chose them, so warning on every command would only be noise.
var retiredSections = []string{
	"hooks", // passive git hooks, removed with the move to jj (#23)
}

// retired reports whether key lies in a retired section.
func retired(key string) bool {
	for _, s := range retiredSections {
		if key == s || strings.HasPrefix(key, s+".") {
			return true
		}
	}
	return false
}

// newViper returns a viper instance holding only the built-in defaults. A
// fresh instance per Init keeps one read from leaking into the next.
func newViper() *viper.Viper {
	v := viper.New()
	setDefaults(v)
	return v
}

// defaultConfig is the config built from the defaults alone.
func defaultConfig() *Config {
	c, _, err := decode(newViper())
	if err != nil {
		// The defaults are fixed and always decode.
		panic(fmt.Sprintf("config: built-in defaults do not decode: %v", err))
	}
	return c
}

// decode unmarshals v into a Config and returns any keys that match no
// field. Decoding is strict: a value of the wrong type ("abc" for a number,
// true for a number) or a fractional number for an integer setting is an
// error rather than a silent conversion.
func decode(v *viper.Viper) (*Config, []string, error) {
	c := &Config{}
	var md mapstructure.Metadata
	err := v.Unmarshal(c, func(dc *mapstructure.DecoderConfig) {
		dc.Metadata = &md
		dc.WeaklyTypedInput = false
		dc.DecodeHook = mapstructure.ComposeDecodeHookFunc(
			wholeNumberHook,
			// viper's own defaults, which a custom hook replaces.
			mapstructure.StringToTimeDurationHookFunc(),
			mapstructure.StringToSliceHookFunc(","),
		)
	})
	if err != nil {
		return nil, nil, err
	}

	// Expand tilde in paths
	c.Discovery.BaseDirs = expandPaths(c.Discovery.BaseDirs)
	c.Worktree.MainsDir = expandPath(c.Worktree.MainsDir)
	c.Worktree.WorktreesDir = expandPath(c.Worktree.WorktreesDir)
	c.Rig.Dir = expandPath(c.Rig.Dir)
	c.Dash.Editor = expandPath(c.Dash.Editor)

	sort.Strings(md.Unused)
	return c, md.Unused, nil
}

// wholeNumberHook rejects a fractional number for an integer setting, which
// mapstructure would otherwise truncate (port = 9000.7 becoming 9000).
func wholeNumberHook(from, to reflect.Type, data any) (any, error) {
	if from.Kind() != reflect.Float32 && from.Kind() != reflect.Float64 {
		return data, nil
	}
	switch to.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
	default:
		return data, nil
	}
	f := reflect.ValueOf(data).Float()
	if f != math.Trunc(f) {
		return nil, fmt.Errorf("expected a whole number, got %v", f)
	}
	return data, nil
}

// decodeErrorText flattens mapstructure's multi-line error into one line,
// dropping its "decoding failed due to the following error(s):" preamble.
func decodeErrorText(err error) string {
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) {
		return err.Error()
	}
	var parts []string
	for _, e := range joined.Unwrap() {
		parts = append(parts, e.Error())
	}
	sort.Strings(parts)
	return strings.Join(parts, "; ")
}

// warnf prints a config warning once per process.
func warnf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if warned[msg] {
		return
	}
	warned[msg] = true
	fmt.Fprint(warnOut, msg)
}

// setDefaults sets default configuration values.
func setDefaults(v *viper.Viper) {
	home, _ := os.UserHomeDir()

	// Default author to jj user.email, falling back to user.name or env vars.
	v.SetDefault("author", defaultAuthor())

	v.SetDefault("discovery.base_dirs", []string{filepath.Join(home, "Documents", "GitHub")})
	v.SetDefault("worktree.mains_dir", filepath.Join(home, "Documents", "GitHub", "mains"))
	v.SetDefault("worktree.worktrees_dir", filepath.Join(home, "Documents", "GitHub", "worktrees"))
	v.SetDefault("discovery.scan_depth", 4)
	v.SetDefault("discovery.exclude_patterns", []string{
		"node_modules", ".cache", "vendor", "dist",
	})
	v.SetDefault("ui.icons", false)
	v.SetDefault("ui.tilde_home", true)
	v.SetDefault("status.default_sort", "activity")
	v.SetDefault("status.stale_days", 14)
	v.SetDefault("status.refresh_interval", 5)
	v.SetDefault("status.show_spec_column", true)
	v.SetDefault("doctor.exclude_bookmarks", []string{"main", "master", "develop", "release/*"})
	v.SetDefault("doctor.spec_required", false)
	v.SetDefault("cache.pr_ttl", 120)
	v.SetDefault("cache.jira_ttl", 600)
	v.SetDefault("sync.create_prs", false)
	v.SetDefault("sync.gh_stack", "auto")
	v.SetDefault("rig.dir", filepath.Join(home, "Documents", "GitHub", "rigs"))
	v.SetDefault("rig.org_prefixes", []string{})
	v.SetDefault("rig.sparse", true)
	v.SetDefault("rig.verify_on_new", true)
	v.SetDefault("rig.freeze", false)
}

// createDefaultConfig creates a default config file.
func createDefaultConfig(path string) error {
	home, _ := os.UserHomeDir()

	content := fmt.Sprintf(`# wgo configuration

[discovery]
# Base directories to scan for repositories
base_dirs = ["%s"]

# Maximum depth to scan (0 = unlimited)
scan_depth = 4

# Patterns to exclude from discovery
exclude_patterns = ["node_modules", ".cache", "vendor", "dist"]

[worktree]
# Where to clone main branches (owner/repo layout)
mains_dir = "~/Documents/GitHub/mains"

# Where to create feature worktrees (branch/repo layout)
worktrees_dir = "~/Documents/GitHub/worktrees"

[rig]
# Where "wgo rig" materialises pinned multi-checkout Go workspaces. Rigs are
# deliberately excluded from discovery, "wgo ls", "wgo status" and "wgo clean":
# they hold several checkouts of the same repo pinned to released tags, which
# would otherwise look like a pile of stale worktrees.
dir = "~/Documents/GitHub/rigs"

# Module path prefixes to check out from source; everything else is left to the
# module cache. "wgo rig new" needs at least one, so fill this in (or pass --org)
# before your first rig, e.g.:
#   org_prefixes = ["github.com/your-org", "github.com/a-sibling-org"]
org_prefixes = []

# Check out only each module's own subdirectory rather than the whole repo.
sparse = true

# Run drift detection right after creating a rig. Promoting modules to the
# workspace can only raise third-party versions, so a rig can quietly build
# against different dependencies than the artifact it reproduces.
verify_on_new = true

# Automatically pin drifted dependencies back to the baseline. Off by default:
# forcing a version down can break a member module.
freeze = false

[ui]
# Display icons in output
icons = false

# Display home directory as ~ in output
tilde_home = true

[doctor]
# Bookmarks (glob patterns) exempt from spec enforcement, typically default branches.
exclude_bookmarks = ["main", "master", "develop", "release/*"]

# When true, "wgo doctor" warns (or fails with --strict) on workspaces whose
# current bookmark has no recorded spec file. Opt-in.
spec_required = false

[cache]
# How long (seconds) a cached PR entry stays fresh before "wgo statusline"
# triggers a background refresh. Used by the ~/.wgo/cache/pr on-disk cache.
pr_ttl = 120

# How long (seconds) a cached Jira ticket status stays fresh. Jira status
# changes slowly, so this defaults to 600s (10m). Used by ~/.wgo/cache/jira.
jira_ttl = 600

[sync]
# Open draft PRs for bookmarked changes that lack one during "wgo sync"
# (also available per-run via --create-prs). Each new PR is based on the
# nearest ancestor with a PR, else the default base.
create_prs = false

# How stack topology is published to GitHub:
#   "auto" - use GitHub's native Stack (via "gh stack link") when available,
#            else fall back to the wgo-stack marker block in each PR body
#   "off"  - always use the wgo-stack marker
#   "on"   - require native linking; error if "gh stack" is unavailable
gh_stack = "auto"

# [dash]
# Settings for "wgo dash", the local live dashboard. All optional.
# port = 8766                   # loopback port (--port overrides)
# terminal = "command"          # Open tab: "command" (requires terminal_command) or unset
# terminal_command = ["wezterm", "start", "--cwd", "{workspace}"]  # terminal argv; unset falls back to copyable cd
# resume = "claude"             # Resume action: "claude", "codex", or "opencode"; empty hides it
# editor = "zed"                # Editor/Plan/Spec: one executable, no arguments; tried before code
# refresh_seconds = 30          # background re-collection interval (5 to 3600)
# days = 14                     # activity window (--days overrides)
# inventory_ttl_seconds = 300   # the people's open PRs stay fresh this long (60 to 86400); merged/closed ones 6x as long
# ticket_prefixes = ["TEAM"]    # Jira keys that count in PR titles and bodies (default: [jira] projects)
#
# People whose PRs and tickets the dash follows. Without any entries it
# follows [pair]'s teammate. You (the authenticated GitHub user) are always
# added once wgo knows your login.
# [[dash.people]]
# github = "alice"              # GitHub login (required)
# jira = "alice@example.com"    # Jira account ID, email or currentUser() (optional)
# name = "Alice"                # display name (optional)
#
# Thresholds of the derived facts: whose move a PR is, and which checks
# fail across a repository's open PRs rather than because of one PR.
# [dash.facts]
# stale_days = 30               # an open PR not updated this long is stale (1 to 3650)
# systemic_ratio = 0.6          # a check failing on this share of a repo's open PRs fails everywhere (above 0, at most 1)
# systemic_min_prs = 3          # ...if it ran on at least this many open PRs (2 to 1000)

# [pr.triage]
# Logins whose reviews are not human activity, as case-insensitive regexes.
# Setting it replaces the default list.
# bot_logins = ['\[bot\]$', '^github-actions', '^sonarqubecloud', '^codecov', 'gemini', 'copilot', 'coderabbit', '^dependabot', '^renovate']
#
# Buckets of wgo pr triage, in order; a PR goes to the first whose match (a
# wgo dash query over PR fields) holds. The last rule has no match and takes
# every PR the others did not. Setting any replaces the defaults.
# [[pr.triage.rules]]
# bucket = "land"
# note = "Approved: merge it, or fix what blocks it."
# match = "review:approved;!prstate:draft"
# [[pr.triage.rules]]
# bucket = "parked"

# [review]
# Settings for "wgo review" (collect, slice, graph). All optional.
# Bot login patterns are case-insensitive regexes. Setting bot_logins replaces
# the built-in defaults; extra_bot_logins appends org-specific service accounts.
# bot_logins = ['\[bot\]$', '-bot$', '-automation$', 'copilot', '^coderabbit', '^github-actions', '^renovate', '^dependabot', '^gemini-code-assist$', '^github-advanced-security$']
# extra_bot_logins = ['^myorg-automation$']
# jira_projects = ["TEAM"]

# [pair]
# GitHub handle of your pairing teammate (enables pair features in team, plan, spec)
# Use GitHub handles here — spec frontmatter authors: should match these values.
# teammate = "sujankota"
# display_name = "Sujan"
# teammate_jira = "sujan.kotakar"       # optional, defaults to teammate

# [jira]
# project         = "WGO"    # informational project key
# default_project = "WGO"    # fallback project used by: wgo add --jira
# default_type    = "Task"   # fallback issue type used by: wgo add --jira
# board           = 305      # default board id used by: wgo dash
# site            = "your-org.atlassian.net"  # optional; auto-detected from twg when omitted
#
# This site's custom field IDs, for the ticket facts in "wgo dash". Each is
# optional and overrides discovery; "none" means the site has no such field.
# twg discovers custom IDs through field update-metadata and caches them for
# 7 days per site. To inspect a ticket's editable field IDs directly:
#   twg jira workitem field update-metadata --id TEAM-123 -o json
# [jira.fields]
# story_points = "customfield_10016"
# sprint       = "customfield_10020"
# team         = "customfield_10001"
# epic_link    = "customfield_10014"  # legacy epic link; not needed when epics show as parent
#
# Per-repo/path rules — first match wins; either field is sufficient
# [[jira.project_rules]]
# repo    = "myorg/*"          # filepath.Match glob against "owner/repo"
# project = "PROJ"
# type    = "Story"            # optional; overrides default_type
#
# [[jira.project_rules]]
# repo    = "myorg/monorepo"   # repo OR path — either triggers the rule
# path    = "packages/billing" # substring of current working directory
# project = "BILL"
`, filepath.Join(home, "Documents", "GitHub"))

	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return err
	}

	return nil
}

// defaultAuthor returns the user's email (preferred) or display name from jj
// config for filtering commits. Falls back to the JJ_EMAIL / JJ_USER env vars
// so containers and CI without `jj config get` still pick up identity.
func defaultAuthor() string {
	if v := jjConfigValue("user.email"); v != "" {
		return v
	}
	if v := jjConfigValue("user.name"); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("JJ_EMAIL")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("JJ_USER")); v != "" {
		return v
	}
	return ""
}

// jjConfigValue returns the value of a jj config key, stripping any
// surrounding quotes that `jj config get` may add.
func jjConfigValue(key string) string {
	out, err := exec.Command("jj", "config", "get", key).Output()
	if err != nil {
		return ""
	}
	v := strings.TrimSpace(string(out))
	v = strings.Trim(v, `"`)
	return v
}

// expandPath expands a leading ~ to the user's home directory.
func expandPath(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, path[1:])
	}
	return path
}

// expandPaths expands ~ in a slice of paths.
func expandPaths(paths []string) []string {
	expanded := make([]string, len(paths))
	for i, p := range paths {
		expanded[i] = expandPath(p)
	}
	return expanded
}

// Get returns the current configuration.
func Get() *Config {
	return cfg
}
