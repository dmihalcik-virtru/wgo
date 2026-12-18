package review

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/atomicfile"
	"github.com/dmihalcik-virtru/wgo/internal/github"
)

const (
	defaultSearchPause = 2100 * time.Millisecond
	searchCap          = 1000
	gqlBatchSize       = 40
	jiraBatchSize      = 20
	teamMaxMembers     = 40
	teamCacheTTL       = 7 * 24 * time.Hour
	bodyExcerptLimit   = 800
	adfDescLimit       = 600
	defaultSPField     = "customfield_10004"
	defaultSprintField = "customfield_10007"
)

var followupFixRe = regexp.MustCompile(`(?i)^[^\p{L}\p{N}_]*fix`)

// DefaultSources returns the default set of review data sources.
func DefaultSources() map[string]bool {
	return map[string]bool{
		"github":   true,
		"jira":     true,
		"teams":    true,
		"releases": true,
		"local":    true,
	}
}

// ParseSources parses a comma-separated list of source names.
func ParseSources(s string) (map[string]bool, error) {
	valid := DefaultSources()
	out := map[string]bool{}
	for _, part := range strings.Split(s, ",") {
		name := strings.TrimSpace(strings.ToLower(part))
		if name == "" {
			continue
		}
		if !valid[name] {
			return nil, fmt.Errorf("unknown source %q; valid sources: github, jira, teams, releases, local", name)
		}
		out[name] = true
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("at least one source is required (github, jira, teams, releases, local)")
	}
	return out, nil
}

// CollectOptions configures a review collection run.
type CollectOptions struct {
	CacheDir     string
	Since        time.Time
	Until        time.Time
	Label        string
	Sources      map[string]bool
	Refresh      bool
	SPField      string
	SprintField  string
	JiraWorkers  int
	JiraProjects []string
	Bots         *BotMatcher
	Now          func() time.Time
	SearchPause  *time.Duration // nil uses defaultSearchPause; pointer to 0 disables pause in tests
	Logf         func(string, ...any)
	GitHub       GitHubAPI
	Jira         JiraAPI
	Local        LocalAPI
}

// CollectResult is the compact JSON summary printed by `wgo review collect`.
type CollectResult struct {
	RunDir     string         `json:"run_dir"`
	Counts     map[string]int `json:"counts"`
	Errors     int            `json:"errors"`
	Truncation int            `json:"truncation"`
	Unenriched int            `json:"unenriched"`
}

// slimIssue is the compact cached shape of a GitHub search/issues hit.
type slimIssue struct {
	URL      string   `json:"url"`
	NodeID   string   `json:"node_id"`
	Repo     string   `json:"repo"`
	Number   int      `json:"number"`
	Title    string   `json:"title"`
	State    string   `json:"state"`
	Author   string   `json:"author"`
	Created  string   `json:"created"`
	Closed   *string  `json:"closed"`
	Merged   *string  `json:"merged"`
	Comments int      `json:"comments"`
	Labels   []string `json:"labels"`
}

// slimCommit is the compact cached shape of a GitHub search/commits hit.
type slimCommit struct {
	URL     string `json:"url"`
	SHA     string `json:"sha"`
	Repo    string `json:"repo"`
	Message string `json:"message"`
	Date    string `json:"date"`
}

type githubMonthCache struct {
	FetchedAt  *string      `json:"fetched_at"`
	Truncation []string     `json:"truncation"`
	Failed     []string     `json:"failed"`
	Authored   []slimIssue  `json:"authored"`
	Reviewed   []slimIssue  `json:"reviewed"`
	Commented  []slimIssue  `json:"commented"`
	Issues     []slimIssue  `json:"issues"`
	Commits    []slimCommit `json:"commits"`
}

type jiraMonthCache struct {
	FetchedAt    *string  `json:"fetched_at"`
	Failed       []string `json:"failed"`
	Resolved     []string `json:"resolved"`
	Reported     []string `json:"reported"`
	Transitioned []string `json:"transitioned"`
}

type teamsCache struct {
	Fetched float64             `json:"_fetched"`
	Orgs    []string            `json:"orgs"`
	Members map[string][]string `json:"members"`
	Mine    []string            `json:"mine"`
}

type collector struct {
	opts       CollectOptions
	bots       *BotMatcher
	nowFn      func() time.Time
	pause      time.Duration
	errors     []string
	truncated  []string
	errMu      sync.Mutex
	searchOnce bool
}

func (c *collector) addError(msg string) {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	c.errors = append(c.errors, msg)
}

func (c *collector) addTruncation(msg string) {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	c.truncated = append(c.truncated, msg)
}

func (c *collector) logf(format string, args ...any) {
	if c.opts.Logf != nil {
		c.opts.Logf(format, args...)
	}
}

func (c *collector) now() time.Time {
	return c.nowFn().UTC()
}

// Collect gathers GitHub, Jira, teams, releases, and local context for a
// review period and writes ledger.jsonl, people.json, coverage.json, and
// (when enabled) local.json into <CacheDir>/runs/<Label>/.
func Collect(ctx context.Context, opts CollectOptions) (*CollectResult, error) {
	if opts.CacheDir == "" {
		return nil, fmt.Errorf("review collect: CacheDir is required")
	}
	if opts.Since.IsZero() || opts.Until.IsZero() {
		return nil, fmt.Errorf("review collect: Since and Until dates are required")
	}
	since := dateOnlyUTC(opts.Since)
	until := dateOnlyUTC(opts.Until)
	if since.After(until) {
		return nil, fmt.Errorf("period starts %s, after %s", since.Format(dateLayout), until.Format(dateLayout))
	}
	if opts.Label == "" {
		opts.Label = fmt.Sprintf("%s_%s", since.Format(dateLayout), until.Format(dateLayout))
	}
	if len(opts.Sources) == 0 {
		opts.Sources = DefaultSources()
	}
	if opts.JiraWorkers <= 0 {
		opts.JiraWorkers = 8
	}
	bots := opts.Bots
	if bots == nil {
		bots = DefaultBotMatcher()
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	pause := defaultSearchPause
	if opts.SearchPause != nil {
		pause = *opts.SearchPause
	}
	if opts.GitHub == nil && (opts.Sources["github"] || opts.Sources["teams"] || opts.Sources["releases"]) {
		opts.GitHub = NewDefaultGitHubAPI(opts.Logf)
	}
	if opts.Jira == nil && opts.Sources["jira"] {
		opts.Jira = DefaultJiraAPI{}
	}
	if opts.Local == nil && opts.Sources["local"] {
		opts.Local = DefaultLocalAPI{}
	}

	c := &collector{
		opts:  opts,
		bots:  bots,
		nowFn: nowFn,
		pause: pause,
	}

	me := ""
	if opts.Sources["github"] || opts.Sources["teams"] || opts.Sources["releases"] {
		var err error
		me, err = opts.GitHub.CurrentUser(ctx)
		if err != nil {
			return nil, fmt.Errorf("resolve GitHub user: %w (set GITHUB_TOKEN or run `gh auth login`)", err)
		}
	}

	outdir := filepath.Join(opts.CacheDir, "runs", opts.Label)
	c.logf("collecting %s..%s for %s -> %s", since.Format(dateLayout), until.Format(dateLayout), me, outdir)

	var ledger []map[string]any
	coverage := map[string]any{
		"period":     []string{since.Format(dateLayout), until.Format(dateLayout)},
		"me":         me,
		"months":     map[string]map[string]any{},
		"truncation": []string{},
	}
	monthsCov := coverage["months"].(map[string]map[string]any)
	var covTrunc []string

	var ghAuthored, ghReviewed, ghCommented, ghIssues []slimIssue
	var ghCommits []slimCommit
	jiraSignals := map[string]map[string]bool{}
	jiraOK := false

	for _, m := range Months(since, until) {
		mc := map[string]any{}
		var failed []string
		if opts.Sources["github"] {
			g := c.githubMonth(ctx, me, m)
			covTrunc = append(covTrunc, g.Truncation...)
			failed = append(failed, g.Failed...)
			ghAuthored = append(ghAuthored, g.Authored...)
			ghReviewed = append(ghReviewed, g.Reviewed...)
			ghCommented = append(ghCommented, g.Commented...)
			ghIssues = append(ghIssues, g.Issues...)
			ghCommits = append(ghCommits, g.Commits...)
			mc["gh_authored"] = len(g.Authored)
			mc["gh_reviewed"] = len(g.Reviewed)
			mc["gh_commented"] = len(g.Commented)
			mc["gh_issues"] = len(g.Issues)
			mc["gh_commits"] = len(g.Commits)
		}
		if opts.Sources["jira"] {
			j := c.jiraMonth(ctx, m)
			failed = append(failed, j.Failed...)
			if len(j.Failed) < 3 {
				jiraOK = true
			}
			for sig, keys := range map[string][]string{
				"resolved":     j.Resolved,
				"reported":     j.Reported,
				"transitioned": j.Transitioned,
			} {
				mc["jira_"+sig] = len(keys)
				for _, k := range keys {
					if jiraSignals[k] == nil {
						jiraSignals[k] = map[string]bool{}
					}
					jiraSignals[k][sig] = true
				}
			}
		}
		if len(failed) > 0 {
			mc["failed"] = failed
		}
		monthsCov[m.Key] = mc
	}

	// Search reviewed PRs through today's month because GitHub matches updated
	// date, not review submission date.
	today := dateOnlyUTC(c.now())
	if opts.Sources["github"] {
		for _, m := range Months(until.AddDate(0, 0, 1), today) {
			if m.First.Year() == until.Year() && m.First.Month() == until.Month() {
				continue
			}
			g := c.githubMonth(ctx, me, m)
			ghReviewed = append(ghReviewed, g.Reviewed...)
			for _, f := range g.Failed {
				if f == "github_reviewed" {
					covTrunc = append(covTrunc, fmt.Sprintf("reviewed %s: search failed, so reviews from the period on PRs updated then are missing", m.Key))
				}
			}
		}
	}

	if opts.Sources["github"] {
		authored := dedupeIssues(ghAuthored, since, until, true)
		ledger = append(ledger, c.buildAuthored(ctx, me, authored, until)...)

		reviewed, revUnenriched := c.buildReviewed(ctx, me, dedupeIssues(ghReviewed, since, until, false), since, until)
		coverage["reviewed_unenriched"] = revUnenriched
		ledger = append(ledger, reviewed...)

		for _, it := range dedupeIssues(ghCommented, since, until, false) {
			kind := "issue_commented"
			if strings.Contains(it.URL, "/pull/") {
				kind = "pr_commented"
			}
			ledger = append(ledger, slimIssueToRow(kind, it, false))
		}
		for _, it := range dedupeIssues(ghIssues, since, until, true) {
			ledger = append(ledger, slimIssueToRow("issue_filed", it, true))
		}

		prRepos := map[string]bool{}
		for _, r := range ledger {
			if r["kind"] == "pr_authored" {
				if repo, _ := r["repo"].(string); repo != "" {
					prRepos[repo] = true
				}
			}
		}
		seenSHA := map[string]slimCommit{}
		for _, cm := range ghCommits {
			seenSHA[cm.SHA] = cm
		}
		direct := map[string][]slimCommit{}
		for _, cm := range seenSHA {
			if InPeriod(cm.Date, since, until) && !prRepos[cm.Repo] {
				direct[cm.Repo] = append(direct[cm.Repo], cm)
			}
		}
		directRepos := sortedKeys(direct)
		for _, repo := range directRepos {
			cs := direct[repo]
			sort.Slice(cs, func(i, j int) bool { return cs[i].Date < cs[j].Date })
			msgs := make([]string, 0, len(cs))
			samples := make([]string, 0, min(8, len(cs)))
			for i, cm := range cs {
				msgs = append(msgs, cm.Message)
				if i < 8 {
					samples = append(samples, cm.Message)
				}
			}
			ledger = append(ledger, map[string]any{
				"kind":    "commit_direct",
				"url":     fmt.Sprintf("https://github.com/%s/commits?author=%s", repo, me),
				"repo":    repo,
				"title":   fmt.Sprintf("%d commits outside any authored PR", len(cs)),
				"created": cs[0].Date,
				"count":   len(cs),
				"samples": samples,
				"tickets": TicketsIn(msgs...),
			})
		}

		if opts.Sources["releases"] {
			ledger = append(ledger, c.collectReleases(ctx, me, prRepos, since, until)...)
		}
	}

	prefixCounts := map[string]int{}
	for _, r := range ledger {
		for _, t := range stringSlice(r["tickets"]) {
			prefix := strings.SplitN(t, "-", 2)[0]
			prefixCounts[prefix]++
		}
	}
	projects := map[string]bool{}
	for k := range jiraSignals {
		projects[strings.SplitN(k, "-", 2)[0]] = true
	}
	for _, p := range opts.JiraProjects {
		if p = strings.TrimSpace(p); p != "" {
			projects[p] = true
		}
	}
	if !jiraOK {
		for p, n := range prefixCounts {
			if n >= 3 {
				projects[p] = true
			}
		}
		coverage["jira_projects_inferred"] = "Jira skipped or failed: projects are ticket prefixes cited 3+ times"
	}

	// Fetch primary cited tickets on authored PRs so they receive epic metadata.
	if opts.Sources["jira"] {
		cited := map[string]bool{}
		for _, r := range ledger {
			if r["kind"] == "pr_authored" {
				if tix := stringSlice(r["tickets"]); len(tix) > 0 {
					cited[tix[0]] = true
				}
			}
		}
		for _, t := range sortedBoolKeys(cited) {
			if jiraSignals[t] == nil && projects[strings.SplitN(t, "-", 2)[0]] {
				jiraSignals[t] = map[string]bool{"linked": true}
			}
		}
	}

	if opts.Sources["jira"] && len(jiraSignals) > 0 {
		site := c.jiraSite(ctx)
		keys := sortedMapKeys(jiraSignals)
		spField, sprintField := c.resolveJiraFields(ctx, keys[0])
		c.logf("  jira bulk-get: %d issues", len(keys))
		issues := c.jiraIssues(ctx, keys, spField, sprintField)
		parentSet := map[string]bool{}
		for _, iss := range issues {
			if iss != nil {
				if p, _ := iss["parent"].(string); p != "" && jiraSignals[p] == nil {
					parentSet[p] = true
				}
			}
		}
		epics := map[string]map[string]any{}
		if len(parentSet) > 0 {
			for _, e := range c.jiraIssues(ctx, sortedBoolKeys(parentSet), spField, sprintField) {
				if e != nil {
					if k, _ := e["key"].(string); k != "" {
						epics[k] = e
					}
				}
			}
		}
		resolvedCount := 0
		hasSP := false
		for _, iss := range issues {
			if iss == nil {
				continue
			}
			key, _ := iss["key"].(string)
			rec := map[string]any{}
			for k, v := range iss {
				if !strings.HasPrefix(k, "_") {
					rec[k] = v
				}
			}
			rec["kind"] = "jira"
			urlVal, _ := iss["url"].(string)
			if urlVal == "" {
				if site != "" {
					urlVal = fmt.Sprintf("https://%s/browse/%s", site, key)
				} else {
					urlVal = key
				}
			}
			rec["url"] = urlVal
			rec["title"] = iss["summary"]
			rec["signals"] = sortedBoolKeys(jiraSignals[key])
			if parentKey, _ := iss["parent"].(string); parentKey != "" && epics[parentKey] != nil {
				rec["parent_status"] = epics[parentKey]["status"]
			} else {
				rec["parent_status"] = nil
			}
			ledger = append(ledger, rec)
			if res, _ := rec["resolved"].(string); res != "" {
				resolvedCount++
				if rec["story_points"] != nil {
					hasSP = true
				}
			}
		}
		if resolvedCount > 0 && !hasSP {
			c.addError(fmt.Sprintf("jira story points: none of %d resolved issues has %s; wrong --sp-field?", resolvedCount, spField))
		}
	}

	// Build people.json.
	counterparts := map[string]*Counterpart{}
	bump := func(login, field string) {
		if login == "" || login == me || c.bots.Match(login) {
			return
		}
		cp := counterparts[login]
		if cp == nil {
			cp = &Counterpart{}
			counterparts[login] = cp
		}
		switch field {
		case "reviewed_my_prs":
			cp.ReviewedMyPRs++
		case "built_on_my_prs":
			cp.BuiltOnMyPRs++
		case "i_reviewed":
			cp.IReviewed++
		case "discussed":
			cp.Discussed++
		}
	}
	for _, r := range ledger {
		switch r["kind"] {
		case "pr_authored":
			if revs, ok := r["reviewers"].(map[string]map[string]int); ok {
				for login := range revs {
					bump(login, "reviewed_my_prs")
				}
			}
			for _, login := range stringSlice(r["downstream_others"]) {
				bump(login, "built_on_my_prs")
			}
		case "pr_reviewed":
			if author, _ := r["author"].(string); author != "" {
				bump(author, "i_reviewed")
			}
		case "pr_commented", "issue_commented":
			if author, _ := r["author"].(string); author != "" {
				bump(author, "discussed")
			}
		}
	}

	people := People{
		Counterparts: map[string]Counterpart{},
		Teams:        map[string][]string{},
		MyTeams:      []string{},
	}
	for login, cp := range counterparts {
		people.Counterparts[login] = *cp
	}
	if opts.Sources["teams"] && opts.Sources["github"] {
		orgs := map[string]bool{}
		for _, r := range ledger {
			if repo, _ := r["repo"].(string); repo != "" {
				if org, _, ok := strings.Cut(repo, "/"); ok {
					orgs[org] = true
				}
			}
		}
		members, mine := c.teamMap(ctx, orgs)
		people.MyTeams = mine
		for login := range people.Counterparts {
			if t := members[login]; len(t) > 0 {
				people.Teams[login] = t
			} else {
				people.Teams[login] = []string{}
			}
		}
	}

	// Filter non-project ticket look-alikes (e.g. ML-KEM-768 -> KEM-768).
	jiraKeysSeen := map[string]bool{}
	for _, r := range ledger {
		if r["kind"] == "jira" {
			if k, _ := r["key"].(string); k != "" {
				jiraKeysSeen[k] = true
			}
		}
	}
	dropped := map[string]int{}
	for _, r := range ledger {
		if _, has := r["tickets"]; !has {
			continue
		}
		kept := []string{}
		for _, t := range stringSlice(r["tickets"]) {
			prefix := strings.SplitN(t, "-", 2)[0]
			if projects[prefix] {
				kept = append(kept, t)
			} else {
				dropped[prefix]++
			}
		}
		r["tickets"] = kept
	}

	coverage["dropped_ticket_prefixes"] = dropped
	coverage["jira_projects"] = sortedBoolKeys(projects)

	tixCited := map[string]bool{}
	counts := map[string]int{}
	prsWithoutTicket := 0
	var unenriched []string
	var resolvedWithoutPR []string
	for _, r := range ledger {
		kind, _ := r["kind"].(string)
		counts[kind]++
		for _, t := range stringSlice(r["tickets"]) {
			tixCited[t] = true
		}
		if kind == "pr_authored" {
			if len(stringSlice(r["tickets"])) == 0 {
				prsWithoutTicket++
			}
			if enr, _ := r["enriched"].(bool); !enr {
				if u, _ := r["url"].(string); u != "" {
					unenriched = append(unenriched, u)
				}
			}
		}
	}
	for _, r := range ledger {
		if r["kind"] == "jira" {
			key, _ := r["key"].(string)
			if containsStr(stringSlice(r["signals"]), "resolved") && !tixCited[key] {
				resolvedWithoutPR = append(resolvedWithoutPR, key)
			}
		}
	}
	sort.Strings(unenriched)
	sort.Strings(resolvedWithoutPR)
	if unenriched == nil {
		unenriched = []string{}
	}
	if resolvedWithoutPR == nil {
		resolvedWithoutPR = []string{}
	}

	var unfetched []string
	for k, sigs := range jiraSignals {
		if len(sigs) == 1 && sigs["linked"] && !jiraKeysSeen[k] {
			unfetched = append(unfetched, k)
		}
	}
	sort.Strings(unfetched)
	unfetchedCap := unfetched
	if len(unfetchedCap) > 200 {
		unfetchedCap = unfetchedCap[:200]
	}
	if unfetchedCap == nil {
		unfetchedCap = []string{}
	}

	covTrunc = append(covTrunc, c.truncated...)
	if covTrunc == nil {
		covTrunc = []string{}
	}
	errs := c.errors
	if errs == nil {
		errs = []string{}
	}

	coverage["truncation"] = covTrunc
	coverage["errors"] = errs
	coverage["counts"] = counts
	coverage["prs_authored"] = counts["pr_authored"]
	coverage["prs_without_ticket"] = prsWithoutTicket
	coverage["unenriched"] = unenriched
	coverage["resolved_tickets_without_pr"] = resolvedWithoutPR
	coverage["cited_tickets_unfetched_count"] = len(unfetched)
	coverage["cited_tickets_unfetched"] = unfetchedCap

	activity := map[string]int{}
	measured := map[string]int{}
	failedMonths := map[string][]string{}
	for m, mc := range monthsCov {
		n := intVal(mc["gh_authored"]) + intVal(mc["gh_reviewed"]) + intVal(mc["jira_resolved"])
		activity[m] = n
		if f := stringSlice(mc["failed"]); len(f) > 0 {
			failedMonths[m] = f
		} else {
			measured[m] = n
		}
	}
	if len(measured) >= 3 {
		vals := make([]int, 0, len(measured))
		for _, n := range measured {
			vals = append(vals, n)
		}
		sort.Ints(vals)
		med := vals[len(vals)/2]
		quiet := map[string]int{}
		for m, n := range measured {
			if float64(n) < 0.4*float64(med) {
				quiet[m] = n
			}
		}
		coverage["quiet_months"] = quiet
	} else {
		coverage["quiet_months"] = "n/a: fewer than 3 fully fetched months in period"
	}
	coverage["failed_months"] = failedMonths
	coverage["monthly_activity"] = activity

	// Sort ledger chronologically by created or resolved.
	sort.SliceStable(ledger, func(i, j int) bool {
		return ledgerSortKey(ledger[i]) < ledgerSortKey(ledger[j])
	})

	if err := os.MkdirAll(outdir, 0o755); err != nil {
		return nil, fmt.Errorf("create run dir %s: %w", outdir, err)
	}
	if err := writeJSONLAtomic(filepath.Join(outdir, "ledger.jsonl"), ledger); err != nil {
		return nil, err
	}
	if err := writeJSONAtomic(filepath.Join(outdir, "people.json"), people); err != nil {
		return nil, err
	}
	if opts.Sources["local"] {
		loc, locErrs := opts.Local.Collect(since, until, today)
		for _, e := range locErrs {
			c.addError(e)
		}
		coverage["errors"] = c.errors
		ghRepos := map[string]bool{}
		myOrgs := map[string]bool{}
		for _, r := range ledger {
			if repo, _ := r["repo"].(string); repo != "" {
				ghRepos["https://github.com/"+repo] = true
				if org, _, ok := strings.Cut(repo, "/"); ok {
					myOrgs[org] = true
				}
			}
		}
		uncoveredSet := map[string]bool{}
		for _, u := range loc.Repos {
			parts := strings.Split(u, "/")
			if len(parts) >= 4 && myOrgs[parts[3]] && !ghRepos[u] {
				uncoveredSet[u] = true
			}
		}
		coverage["local_repos_without_github_activity"] = sortedBoolKeys(uncoveredSet)
		if err := writeJSONAtomic(filepath.Join(outdir, "local.json"), loc); err != nil {
			return nil, err
		}
	} else {
		_ = os.Remove(filepath.Join(outdir, "local.json"))
	}
	if err := writeJSONAtomic(filepath.Join(outdir, "coverage.json"), coverage); err != nil {
		return nil, err
	}

	return &CollectResult{
		RunDir:     outdir,
		Counts:     counts,
		Errors:     len(c.errors),
		Truncation: len(covTrunc),
		Unenriched: len(unenriched),
	}, nil
}

func ledgerSortKey(r map[string]any) string {
	if s, _ := r["created"].(string); s != "" {
		return s
	}
	if s, _ := r["resolved"].(string); s != "" {
		return s
	}
	return ""
}

// ---------------------------------------------------------------- GitHub month

func (c *collector) pauseSearch(ctx context.Context) error {
	if !c.searchOnce {
		c.searchOnce = true
		return nil
	}
	return sleepContext(ctx, c.pause)
}

func (c *collector) searchIssueRange(ctx context.Context, kind, tmpl string, first, last time.Time, trunc *[]string) ([]slimIssue, error) {
	q := strings.ReplaceAll(tmpl, "{range}", first.Format(dateLayout)+".."+last.Format(dateLayout))
	var items []slimIssue
	total := 0
	for page := 1; ; page++ {
		if err := c.pauseSearch(ctx); err != nil {
			return nil, err
		}
		res, err := c.opts.GitHub.SearchIssues(ctx, q, page)
		if err != nil {
			return nil, err
		}
		total = res.TotalCount
		if total > searchCap && first.Before(last) {
			mid := first.AddDate(0, 0, int(last.Sub(first).Hours()/24)/2)
			left, err := c.searchIssueRange(ctx, kind, tmpl, first, mid, trunc)
			if err != nil {
				return nil, err
			}
			right, err := c.searchIssueRange(ctx, kind, tmpl, mid.AddDate(0, 0, 1), last, trunc)
			if err != nil {
				return nil, err
			}
			return append(left, right...), nil
		}
		if res.IncompleteResults {
			*trunc = append(*trunc, fmt.Sprintf("%s %s..%s: GitHub reported incomplete_results", kind, first.Format(dateLayout), last.Format(dateLayout)))
		}
		for _, it := range res.Items {
			items = append(items, toSlimIssue(it))
		}
		limit := min(total, searchCap)
		if len(items) >= limit || len(res.Items) == 0 {
			break
		}
	}
	if total > searchCap {
		*trunc = append(*trunc, fmt.Sprintf("%s %s..%s: %d results, only %d retrievable", kind, first.Format(dateLayout), last.Format(dateLayout), total, searchCap))
	}
	return items, nil
}

func (c *collector) searchCommitRange(ctx context.Context, tmpl string, first, last time.Time, trunc *[]string) ([]slimCommit, error) {
	q := strings.ReplaceAll(tmpl, "{range}", first.Format(dateLayout)+".."+last.Format(dateLayout))
	var items []slimCommit
	total := 0
	for page := 1; ; page++ {
		if err := c.pauseSearch(ctx); err != nil {
			return nil, err
		}
		res, err := c.opts.GitHub.SearchCommits(ctx, q, page)
		if err != nil {
			return nil, err
		}
		total = res.TotalCount
		if total > searchCap && first.Before(last) {
			mid := first.AddDate(0, 0, int(last.Sub(first).Hours()/24)/2)
			left, err := c.searchCommitRange(ctx, tmpl, first, mid, trunc)
			if err != nil {
				return nil, err
			}
			right, err := c.searchCommitRange(ctx, tmpl, mid.AddDate(0, 0, 1), last, trunc)
			if err != nil {
				return nil, err
			}
			return append(left, right...), nil
		}
		if res.IncompleteResults {
			*trunc = append(*trunc, fmt.Sprintf("commits %s..%s: GitHub reported incomplete_results", first.Format(dateLayout), last.Format(dateLayout)))
		}
		for _, it := range res.Items {
			items = append(items, toSlimCommit(it))
		}
		limit := min(total, searchCap)
		if len(items) >= limit || len(res.Items) == 0 {
			break
		}
	}
	if total > searchCap {
		*trunc = append(*trunc, fmt.Sprintf("commits %s..%s: %d results, only %d retrievable", first.Format(dateLayout), last.Format(dateLayout), total, searchCap))
	}
	return items, nil
}

func toSlimIssue(it GHSearchIssue) slimIssue {
	repo := it.RepositoryURL
	if _, after, ok := strings.Cut(repo, "/repos/"); ok {
		repo = after
	}
	author := ""
	if it.User != nil {
		author = it.User.Login
	}
	var closed, merged *string
	if it.ClosedAt != "" {
		s := it.ClosedAt
		closed = &s
	}
	if it.PullRequest != nil && it.PullRequest.MergedAt != "" {
		s := it.PullRequest.MergedAt
		merged = &s
	}
	labels := make([]string, 0, len(it.Labels))
	for _, l := range it.Labels {
		labels = append(labels, l.Name)
	}
	return slimIssue{
		URL:      it.HTMLURL,
		NodeID:   it.NodeID,
		Repo:     repo,
		Number:   it.Number,
		Title:    it.Title,
		State:    it.State,
		Author:   author,
		Created:  it.CreatedAt,
		Closed:   closed,
		Merged:   merged,
		Comments: it.Comments,
		Labels:   labels,
	}
}

func toSlimCommit(it GHSearchCommit) slimCommit {
	msg, _, _ := strings.Cut(it.Commit.Message, "\n")
	return slimCommit{
		URL:     it.HTMLURL,
		SHA:     it.SHA,
		Repo:    it.Repository.FullName,
		Message: truncateRunes(msg, 200),
		Date:    it.Commit.Author.Date,
	}
}

func (c *collector) githubMonth(ctx context.Context, me string, m MonthRange) githubMonthCache {
	path := filepath.Join(c.opts.CacheDir, "raw", m.Key, "github.json")
	if !c.opts.Refresh {
		var cached githubMonthCache
		if readJSONFile(path, &cached) && cached.FetchedAt != nil && MonthIsClosed(m.Last, *cached.FetchedAt) {
			return cached
		}
	}
	c.logf("  github %s", m.Key)
	nowStr := c.now().Format(time.RFC3339)
	data := githubMonthCache{
		FetchedAt:  &nowStr,
		Truncation: []string{},
		Failed:     []string{},
		Authored:   []slimIssue{},
		Reviewed:   []slimIssue{},
		Commented:  []slimIssue{},
		Issues:     []slimIssue{},
		Commits:    []slimCommit{},
	}

	issueQueries := []struct {
		name string
		q    string
		dst  *[]slimIssue
	}{
		{"authored", fmt.Sprintf("author:%s is:pr created:{range}", me), &data.Authored},
		{"reviewed", fmt.Sprintf("reviewed-by:%s -author:%s is:pr updated:{range}", me, me), &data.Reviewed},
		{"commented", fmt.Sprintf("commenter:%s -author:%s -reviewed-by:%s updated:{range}", me, me, me), &data.Commented},
		{"issues", fmt.Sprintf("author:%s is:issue created:{range}", me), &data.Issues},
	}
	for _, iq := range issueQueries {
		items, err := c.searchIssueRange(ctx, iq.name, iq.q, m.First, m.Last, &data.Truncation)
		if err != nil {
			c.addError(fmt.Sprintf("github %s %s: %v", iq.name, m.Key, err))
			data.Failed = append(data.Failed, "github_"+iq.name)
			continue
		}
		*iq.dst = items
	}
	commits, err := c.searchCommitRange(ctx, fmt.Sprintf("author:%s author-date:{range}", me), m.First, m.Last, &data.Truncation)
	if err != nil {
		c.addError(fmt.Sprintf("github commits %s: %v", m.Key, err))
		data.Failed = append(data.Failed, "github_commits")
	} else {
		data.Commits = commits
	}

	incomplete := false
	for _, t := range data.Truncation {
		if strings.Contains(t, "incomplete_results") {
			incomplete = true
			break
		}
	}
	if len(data.Failed) > 0 || incomplete {
		data.FetchedAt = nil
	}
	_ = writeJSONAtomic(path, data)
	return data
}

// ---------------------------------------------------------------- GraphQL enrichment

const authoredFields = `... on PullRequest { id url state isDraft createdAt mergedAt closedAt additions deletions
  changedFiles headRefName baseRefName body
  commits { totalCount }
  reviewThreads(first: 100) { totalCount nodes { comments(first: 1) { nodes { author { login } } } } }
  reviews(first: 100) { totalCount nodes { author { login } state submittedAt } }
  closingIssuesReferences(first: 5) { nodes { url } }
}`

const timelineFields = `... on PullRequest { id
  timelineItems(first: 100, itemTypes: [CROSS_REFERENCED_EVENT]) { filteredCount nodes {
    ... on CrossReferencedEvent { createdAt source { __typename
      ... on PullRequest { url title state mergedAt author { login } }
      ... on Issue { url title author { login } } } } } }
}`

const reviewedFieldsFmt = `... on PullRequest { id url state createdAt mergedAt closedAt additions deletions changedFiles
  author { login }
  reviews(first: 50, author: %q) { totalCount nodes { state submittedAt comments { totalCount } } }
}`

func (c *collector) enrichNodes(ctx context.Context, nodeIDs []string, fields, bucket string, useCache bool) map[string]map[string]any {
	cdir := filepath.Join(c.opts.CacheDir, "raw", "gql", bucket)
	out := map[string]map[string]any{}
	var todo []string
	for _, nid := range nodeIDs {
		if useCache && !c.opts.Refresh {
			var cached map[string]any
			if readJSONFile(filepath.Join(cdir, nid+".json"), &cached) && cached != nil {
				out[nid] = cached
				continue
			}
		}
		todo = append(todo, nid)
	}
	if len(todo) > 0 {
		c.logf("  graphql %s: %d PRs", bucket, len(todo))
	}
	for i := 0; i < len(todo); i += gqlBatchSize {
		batch := todo[i:min(i+gqlBatchSize, len(todo))]
		idsJSON, _ := json.Marshal(batch)
		query := fmt.Sprintf("{ nodes(ids: %s) { %s } }", string(idsJSON), fields)
		nodes, gqlErrs, err := c.opts.GitHub.GraphQLNodes(ctx, query)
		if err != nil {
			c.addError(fmt.Sprintf("graphql %s: %d PRs not enriched: %v", bucket, len(batch), err))
			continue
		}
		for _, ge := range gqlErrs {
			who := "?"
			if len(ge.Path) > 1 {
				if idx, ok := ge.Path[1].(float64); ok && int(idx) >= 0 && int(idx) < len(batch) {
					who = batch[int(idx)]
				}
			}
			c.addError(fmt.Sprintf("graphql %s %s: %s %s", bucket, who, ge.Type, truncateRunes(ge.Message, 200)))
		}
		for _, raw := range nodes {
			if len(raw) == 0 || string(raw) == "null" {
				continue
			}
			var node map[string]any
			if err := json.Unmarshal(raw, &node); err != nil || node == nil {
				continue
			}
			id, _ := node["id"].(string)
			if id == "" {
				continue
			}
			out[id] = node
			if useCache {
				state, _ := node["state"].(string)
				if state != "" && state != "OPEN" {
					_ = writeJSONAtomic(filepath.Join(cdir, id+".json"), node)
				}
			}
		}
	}
	return out
}

func (c *collector) noteTruncation(g map[string]any, u string) {
	for _, conn := range []string{"reviews", "reviewThreads", "timelineItems"} {
		cm, _ := g[conn].(map[string]any)
		if cm == nil {
			continue
		}
		nodes, _ := cm["nodes"].([]any)
		n := len(nodes)
		total, ok := optionalInt(cm["filteredCount"])
		if !ok {
			total, ok = optionalInt(cm["totalCount"])
		}
		if ok && total > n {
			c.addTruncation(fmt.Sprintf("%s: %s has %d, only %d read", u, conn, total, n))
		}
	}
}

func livePRState(p slimIssue, g map[string]any) (state string, closed, merged *string) {
	if g == nil {
		return p.State, p.Closed, p.Merged
	}
	state = "closed"
	if s, _ := g["state"].(string); s == "OPEN" {
		state = "open"
	}
	if s, _ := g["closedAt"].(string); s != "" {
		closed = &s
	}
	if s, _ := g["mergedAt"].(string); s != "" {
		merged = &s
	}
	return state, closed, merged
}

func (c *collector) buildAuthored(ctx context.Context, me string, prs []slimIssue, until time.Time) []map[string]any {
	ids := make([]string, 0, len(prs))
	for _, p := range prs {
		ids = append(ids, p.NodeID)
	}
	gql := c.enrichNodes(ctx, ids, authoredFields, "authored", true)
	timeline := c.enrichNodes(ctx, ids, timelineFields, "timeline", false)

	recs := make([]map[string]any, 0, len(prs))
	for _, p := range prs {
		g := map[string]any{}
		for k, v := range gql[p.NodeID] {
			g[k] = v
		}
		for k, v := range timeline[p.NodeID] {
			g[k] = v
		}
		state, closed, merged := livePRState(p, gql[p.NodeID])
		c.noteTruncation(g, p.URL)

		reviewNodes := nestedNodes(g, "reviews")
		reviewers := map[string]map[string]int{}
		botRevSet := map[string]bool{}
		for _, rn := range reviewNodes {
			rm, _ := rn.(map[string]any)
			login := nestedString(rm, "author", "login")
			rstate, _ := rm["state"].(string)
			if login == "" || login == me {
				continue
			}
			if c.bots.Match(login) {
				botRevSet[login] = true
				continue
			}
			if reviewers[login] == nil {
				reviewers[login] = map[string]int{}
			}
			reviewers[login][rstate]++
		}

		refs := []map[string]any{}
		downstreamSet := map[string]bool{}
		reverted := false
		var followupFixes []string
		mergedStr := ""
		if merged != nil {
			mergedStr = *merged
		}
		for _, tn := range nestedNodes(g, "timelineItems") {
			tm, _ := tn.(map[string]any)
			src, _ := tm["source"].(map[string]any)
			if src == nil {
				continue
			}
			srcURL, _ := src["url"].(string)
			if srcURL == "" || srcURL == p.URL {
				continue
			}
			srcTitle, _ := src["title"].(string)
			srcAuthor := nestedString(src, "author", "login")
			srcType, _ := src["__typename"].(string)
			srcMerged := nestedString(src, "mergedAt") != ""
			at, _ := tm["createdAt"].(string)
			refs = append(refs, map[string]any{
				"url":    srcURL,
				"title":  truncateRunes(srcTitle, 120),
				"author": srcAuthor,
				"type":   srcType,
				"merged": srcMerged,
				"at":     at,
			})
			if srcAuthor != "" && srcAuthor != me && !c.bots.Match(srcAuthor) {
				downstreamSet[srcAuthor] = true
			}
			if srcMerged && strings.HasPrefix(strings.ToLower(srcTitle), "revert") {
				reverted = true
			}
			if srcAuthor == me && srcMerged && mergedStr != "" && at > mergedStr && followupFixRe.MatchString(srcTitle) {
				followupFixes = append(followupFixes, srcURL)
			}
		}
		if followupFixes == nil {
			followupFixes = []string{}
		}

		reviewThreads := 0
		for _, tn := range nestedNodes(g, "reviewThreads") {
			tm, _ := tn.(map[string]any)
			comments := nestedNodes(tm, "comments")
			firstAuthor := ""
			if len(comments) > 0 {
				if cm, ok := comments[0].(map[string]any); ok {
					firstAuthor = nestedString(cm, "author", "login")
				}
			}
			if !c.bots.Match(firstAuthor) {
				reviewThreads++
			}
		}
		changesRequested := 0
		for _, states := range reviewers {
			changesRequested += states["CHANGES_REQUESTED"]
		}

		var closingIssues []string
		for _, cn := range nestedNodes(g, "closingIssuesReferences") {
			if cm, ok := cn.(map[string]any); ok {
				if u, _ := cm["url"].(string); u != "" {
					closingIssues = append(closingIssues, u)
				}
			}
		}
		if closingIssues == nil {
			closingIssues = []string{}
		}

		fullBody, _ := g["body"].(string)
		headRef, _ := g["headRefName"].(string)
		baseRef, _ := g["baseRefName"].(string)
		_, enriched := gql[p.NodeID]

		rec := map[string]any{
			"kind":              "pr_authored",
			"url":               p.URL,
			"repo":              p.Repo,
			"number":            p.Number,
			"title":             p.Title,
			"created":           p.Created,
			"labels":            p.Labels,
			"state":             state,
			"closed":            closed,
			"merged":            merged,
			"enriched":          enriched,
			"draft":             g["isDraft"],
			"head":              nilIfEmpty(headRef),
			"base":              nilIfEmpty(baseRef),
			"additions":         g["additions"],
			"deletions":         g["deletions"],
			"changedFiles":      g["changedFiles"],
			"commits":           nestedTotalCount(g, "commits"),
			"review_threads":    reviewThreads,
			"bot_reviewers":     sortedBoolKeys(botRevSet),
			"changes_requested": changesRequested,
			"reviewers":         reviewers,
			"cycle_hours":       HoursBetween(p.Created, mergedStr),
			"closing_issues":    closingIssues,
			"cross_refs":        refs,
			"downstream_others": sortedBoolKeys(downstreamSet),
			"reverted":          reverted,
			"followup_fixes":    followupFixes,
			"tickets":           TicketsIn(p.Title, headRef, truncateRunes(fullBody, 400)),
			"gh_issue_refs":     GHIssueRefs(headRef),
			"body_excerpt":      excerptText(fullBody, bodyExcerptLimit),
		}
		if enriched {
			band, score, drivers := Complexity(ComplexityInput{
				Title:            p.Title,
				Base:             baseRef,
				Additions:        intVal(g["additions"]),
				Deletions:        intVal(g["deletions"]),
				ChangedFiles:     intVal(g["changedFiles"]),
				Commits:          intVal(nestedTotalCount(g, "commits")),
				ReviewThreads:    reviewThreads,
				ChangesRequested: changesRequested,
			}, nil)
			rec["complexity"] = band
			rec["complexity_score"] = score
			rec["complexity_drivers"] = drivers
		} else {
			rec["complexity"] = nil
			rec["complexity_score"] = nil
			rec["complexity_drivers"] = []string{"not enriched"}
		}
		rec["outcome"] = Outcome(reverted, mergedStr, state, p.Created, len(followupFixes), until)
		recs = append(recs, rec)
	}
	return recs
}

func (c *collector) buildReviewed(ctx context.Context, me string, prs []slimIssue, since, until time.Time) ([]map[string]any, []string) {
	ids := make([]string, 0, len(prs))
	for _, p := range prs {
		ids = append(ids, p.NodeID)
	}
	gql := c.enrichNodes(ctx, ids, fmt.Sprintf(reviewedFieldsFmt, me), "reviewed", true)

	var recs []map[string]any
	unenriched := []string{}
	for _, p := range prs {
		g := gql[p.NodeID]
		if g == nil {
			unenriched = append(unenriched, p.URL)
			continue
		}
		c.noteTruncation(g, p.URL)
		var mine []map[string]any
		for _, rn := range nestedNodes(g, "reviews") {
			rm, _ := rn.(map[string]any)
			if InPeriod(nestedString(rm, "submittedAt"), since, until) {
				mine = append(mine, rm)
			}
		}
		if len(mine) == 0 {
			continue
		}
		states := map[string]int{}
		comments := 0
		firstReview := ""
		for _, r := range mine {
			if st, _ := r["state"].(string); st != "" {
				states[st]++
			}
			comments += intVal(nestedTotalCount(r, "comments"))
			if sub, _ := r["submittedAt"].(string); sub != "" && (firstReview == "" || sub < firstReview) {
				firstReview = sub
			}
		}
		state, _, merged := livePRState(p, g)
		recs = append(recs, map[string]any{
			"kind":               "pr_reviewed",
			"url":                p.URL,
			"repo":               p.Repo,
			"number":             p.Number,
			"title":              p.Title,
			"author":             p.Author,
			"created":            p.Created,
			"state":              state,
			"merged":             merged,
			"additions":          g["additions"],
			"deletions":          g["deletions"],
			"changedFiles":       g["changedFiles"],
			"my_review_states":   states,
			"my_review_comments": comments,
			"first_review":       nilIfEmpty(firstReview),
			"tickets":            TicketsIn(p.Title),
		})
	}
	return recs, unenriched
}

func (c *collector) collectReleases(ctx context.Context, me string, repos map[string]bool, since, until time.Time) []map[string]any {
	var recs []map[string]any
	for _, repo := range sortedBoolKeys(repos) {
		rels, err := c.opts.GitHub.RepoReleases(ctx, repo)
		if err != nil {
			c.addError(fmt.Sprintf("releases %s: %v", repo, err))
			continue
		}
		for _, r := range rels {
			if r.Author != nil && r.Author.Login == me && InPeriod(r.PublishedAt, since, until) {
				title := r.Name
				if title == "" {
					title = r.TagName
				}
				recs = append(recs, map[string]any{
					"kind":    "release",
					"url":     r.HTMLURL,
					"repo":    repo,
					"title":   title,
					"created": r.PublishedAt,
				})
			}
		}
	}
	return recs
}

func (c *collector) teamMap(ctx context.Context, orgs map[string]bool) (map[string][]string, []string) {
	path := filepath.Join(c.opts.CacheDir, "raw", "teams.json")
	if !c.opts.Refresh {
		var cached teamsCache
		if readJSONFile(path, &cached) && cached.Fetched > 0 {
			age := c.now().Sub(time.Unix(int64(cached.Fetched), 0))
			if age < teamCacheTTL && containsAll(cached.Orgs, orgs) {
				if cached.Members == nil {
					cached.Members = map[string][]string{}
				}
				if cached.Mine == nil {
					cached.Mine = []string{}
				}
				return cached.Members, cached.Mine
			}
		}
	}
	c.logf("  github teams")
	members := map[string][]string{}
	mine := []string{}
	ok := true

	if myTeams, err := c.opts.GitHub.UserTeams(ctx); err != nil {
		c.addError(fmt.Sprintf("teams mine: %v (try `gh auth refresh -s read:org`)", err))
		ok = false
	} else {
		for _, t := range myTeams {
			if t.Organization.Login != "" && t.Slug != "" {
				mine = append(mine, t.Organization.Login+"/"+t.Slug)
			}
		}
	}

	for _, org := range sortedBoolKeys(orgs) {
		teams, err := c.opts.GitHub.OrgTeams(ctx, org)
		if err != nil {
			if github.IsNotFound(err) || strings.Contains(err.Error(), "Not Found") || strings.Contains(err.Error(), "404") {
				continue // user namespace, not an org
			}
			c.addError(fmt.Sprintf("teams %s: not readable: %v (try `gh auth refresh -s read:org`)", org, err))
			ok = false
			continue
		}
		for _, t := range teams {
			ms, err := c.opts.GitHub.TeamMembers(ctx, org, t.Slug)
			if err != nil {
				c.addError(fmt.Sprintf("teams %s/%s: members not readable: %v", org, t.Slug, err))
				ok = false
				continue
			}
			if len(ms) > teamMaxMembers {
				continue
			}
			slug := org + "/" + t.Slug
			for _, m := range ms {
				if m.Login != "" {
					members[m.Login] = append(members[m.Login], slug)
				}
			}
		}
	}

	if ok {
		_ = writeJSONAtomic(path, teamsCache{
			Fetched: float64(c.now().Unix()),
			Orgs:    sortedBoolKeys(orgs),
			Members: members,
			Mine:    mine,
		})
	}
	return members, mine
}

// ---------------------------------------------------------------- Jira

func (c *collector) jiraSite(ctx context.Context) string {
	site, err := c.opts.Jira.SiteHost(ctx)
	if err != nil {
		c.addError(fmt.Sprintf("jira site: %v; Jira records carry bare keys instead of URLs", err))
		return ""
	}
	return site
}

func (c *collector) resolveJiraFields(ctx context.Context, sampleKey string) (sp, sprint string) {
	sp, sprint = c.opts.SPField, c.opts.SprintField
	if (sp == "" || sprint == "") && sampleKey != "" {
		if ids, err := c.opts.Jira.DiscoverFields(ctx, sampleKey); err == nil {
			if sp == "" && ids.StoryPoints != "" {
				sp = ids.StoryPoints
			}
			if sprint == "" && ids.Sprint != "" {
				sprint = ids.Sprint
			}
		}
	}
	if sp == "" {
		sp = defaultSPField
	}
	if sprint == "" {
		sprint = defaultSprintField
	}
	return sp, sprint
}

func (c *collector) jiraMonth(ctx context.Context, m MonthRange) jiraMonthCache {
	path := filepath.Join(c.opts.CacheDir, "raw", m.Key, "jira.json")
	if !c.opts.Refresh {
		var cached jiraMonthCache
		if readJSONFile(path, &cached) && cached.FetchedAt != nil && MonthIsClosed(m.Last, *cached.FetchedAt) {
			return cached
		}
	}
	c.logf("  jira %s", m.Key)
	s, u := m.First.Format(dateLayout), m.Last.Format(dateLayout)
	nowStr := c.now().Format(time.RFC3339)
	data := jiraMonthCache{
		FetchedAt:    &nowStr,
		Failed:       []string{},
		Resolved:     []string{},
		Reported:     []string{},
		Transitioned: []string{},
	}
	queries := []struct {
		name string
		jql  string
		dst  *[]string
	}{
		{"resolved", fmt.Sprintf(`assignee = currentUser() AND resolved >= "%s" AND resolved <= "%s 23:59"`, s, u), &data.Resolved},
		{"reported", fmt.Sprintf(`reporter = currentUser() AND created >= "%s" AND created <= "%s 23:59"`, s, u), &data.Reported},
		{"transitioned", fmt.Sprintf(`status changed BY currentUser() DURING ("%s", "%s 23:59")`, s, u), &data.Transitioned},
	}
	for _, q := range queries {
		keys, err := c.opts.Jira.SearchKeys(ctx, q.jql)
		if err != nil {
			c.addError(fmt.Sprintf("jira %s %s: %v", q.name, m.Key, err))
			data.Failed = append(data.Failed, "jira_"+q.name)
			data.FetchedAt = nil
			continue
		}
		*q.dst = keys
	}
	_ = writeJSONAtomic(path, data)
	return data
}

func (c *collector) jiraIssues(ctx context.Context, keys []string, spField, sprintField string) []map[string]any {
	cached := map[string]map[string]any{}
	var missing []string
	nowUnix := float64(c.now().Unix())
	for _, key := range keys {
		path := filepath.Join(c.opts.CacheDir, "raw", "jira", key+".json")
		var rec map[string]any
		if readJSONFile(path, &rec) && rec != nil {
			cached[key] = rec
			resolved, _ := rec["resolved"].(string)
			fetched, _ := rec["_fetched"].(float64)
			if !c.opts.Refresh && (resolved != "" || nowUnix-fetched < 86400) {
				continue
			}
		}
		missing = append(missing, key)
	}

	if len(missing) > 0 {
		fields := fmt.Sprintf("key,summary,issuetype,status,resolution,priority,created,resolutiondate,parent,components,labels,assignee,reporter,description,%s,%s", spField, sprintField)
		var batches [][]string
		for i := 0; i < len(missing); i += jiraBatchSize {
			batches = append(batches, missing[i:min(i+jiraBatchSize, len(missing))])
		}

		workers := min(max(1, c.opts.JiraWorkers), len(batches))
		ch := make(chan []string, len(batches))
		for _, b := range batches {
			ch <- b
		}
		close(ch)

		var mu sync.Mutex
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for batch := range ch {
					results, err := c.opts.Jira.BulkGet(ctx, batch, fields)
					if err != nil {
						c.addError(fmt.Sprintf("jira bulk-get %s: %v", strings.Join(batch, ","), err))
						continue
					}
					for _, res := range results {
						if res.Err != nil || len(res.Data) == 0 {
							msg := "work item not returned"
							if res.Err != nil {
								msg = res.Err.Error()
							}
							c.addError(fmt.Sprintf("jira bulk-get %s: %s", res.Input, msg))
							continue
						}
						rec := normalizeJiraIssue(res.Data, spField, sprintField, nowUnix)
						if rec == nil {
							continue
						}
						key, _ := rec["key"].(string)
						if key == "" {
							key = res.Input
							rec["key"] = key
						}
						mu.Lock()
						cached[key] = rec
						mu.Unlock()
						_ = writeJSONAtomic(filepath.Join(c.opts.CacheDir, "raw", "jira", key+".json"), rec)
					}
				}
			}()
		}
		wg.Wait()
	}

	out := make([]map[string]any, len(keys))
	for i, k := range keys {
		out[i] = cached[k]
	}
	return out
}

func normalizeJiraIssue(raw json.RawMessage, spField, sprintField string, fetchedUnix float64) map[string]any {
	var f map[string]any
	if err := json.Unmarshal(raw, &f); err != nil || f == nil {
		return nil
	}
	// Preserve raw description JSON for ADF flattening.
	var rawFields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &rawFields)

	var components []string
	if cs, ok := f["components"].([]any); ok {
		for _, item := range cs {
			if m, ok := item.(map[string]any); ok {
				if name, _ := m["name"].(string); name != "" {
					components = append(components, name)
				}
			}
		}
	}
	if components == nil {
		components = []string{}
	}

	var sprints []string
	if ss, ok := f[sprintField].([]any); ok {
		for _, item := range ss {
			if m, ok := item.(map[string]any); ok {
				if name, _ := m["name"].(string); name != "" {
					sprints = append(sprints, name)
				}
			}
		}
	}
	if sprints == nil {
		sprints = []string{}
	}

	labels := stringSlice(f["labels"])
	if labels == nil {
		labels = []string{}
	}

	return map[string]any{
		"key":             f["key"],
		"url":             f["url"],
		"summary":         f["summary"],
		"type":            nilIfEmpty(nestedString(f, "issuetype", "name")),
		"status":          nilIfEmpty(nestedString(f, "status", "name")),
		"status_category": nilIfEmpty(nestedString(f, "status", "statusCategory", "key")),
		"resolution":      nilIfEmpty(nestedString(f, "resolution", "name")),
		"priority":        nilIfEmpty(nestedString(f, "priority", "name")),
		"created":         f["created"],
		"resolved":        f["resolutiondate"],
		"parent":          nilIfEmpty(nestedString(f, "parent", "key")),
		"parent_summary":  nilIfEmpty(nestedString(f, "parent", "fields", "summary")),
		"parent_type":     nilIfEmpty(nestedString(f, "parent", "fields", "issuetype", "name")),
		"components":      components,
		"labels":          labels,
		"assignee":        nilIfEmpty(nestedString(f, "assignee", "displayName")),
		"reporter":        nilIfEmpty(nestedString(f, "reporter", "displayName")),
		"story_points":    f[spField],
		"sprints":         sprints,
		"description":     ADFText(rawFields["description"], adfDescLimit),
		"_fetched":        fetchedUnix,
	}
}

// ---------------------------------------------------------------- helpers

func dedupeIssues(items []slimIssue, since, until time.Time, filterCreated bool) []slimIssue {
	seen := map[string]slimIssue{}
	var order []string
	for _, it := range items {
		if filterCreated && !InPeriod(it.Created, since, until) {
			continue
		}
		if _, ok := seen[it.URL]; !ok {
			order = append(order, it.URL)
		}
		seen[it.URL] = it
	}
	out := make([]slimIssue, 0, len(order))
	for _, u := range order {
		out = append(out, seen[u])
	}
	return out
}

func slimIssueToRow(kind string, it slimIssue, addTickets bool) map[string]any {
	row := map[string]any{
		"kind":     kind,
		"url":      it.URL,
		"node_id":  it.NodeID,
		"repo":     it.Repo,
		"number":   it.Number,
		"title":    it.Title,
		"state":    it.State,
		"author":   it.Author,
		"created":  it.Created,
		"closed":   it.Closed,
		"merged":   it.Merged,
		"comments": it.Comments,
		"labels":   it.Labels,
	}
	if addTickets {
		row["tickets"] = TicketsIn(it.Title)
	}
	return row
}

func nestedNodes(m map[string]any, key string) []any {
	if m == nil {
		return nil
	}
	sub, _ := m[key].(map[string]any)
	if sub == nil {
		return nil
	}
	nodes, _ := sub["nodes"].([]any)
	return nodes
}

func nestedTotalCount(m map[string]any, key string) any {
	if m == nil {
		return nil
	}
	sub, _ := m[key].(map[string]any)
	if sub == nil {
		return nil
	}
	return sub["totalCount"]
}

func nestedString(m map[string]any, keys ...string) string {
	cur := any(m)
	for _, k := range keys {
		cm, ok := cur.(map[string]any)
		if !ok || cm == nil {
			return ""
		}
		cur = cm[k]
	}
	s, _ := cur.(string)
	return s
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func optionalInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

func intVal(v any) int {
	n, _ := optionalInt(v)
	return n
}

func stringSlice(v any) []string {
	switch s := v.(type) {
	case []string:
		return s
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out
	default:
		return nil
	}
}

func containsStr(xs []string, target string) bool {
	for _, x := range xs {
		if x == target {
			return true
		}
	}
	return false
}

func containsAll(have []string, want map[string]bool) bool {
	set := map[string]bool{}
	for _, h := range have {
		set[h] = true
	}
	for w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}

func sortedBoolKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedKeys[V any](m map[string][]V) []string {
	return sortedMapKeys(m)
}

func readJSONFile(path string, v any) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return json.Unmarshal(b, v) == nil
}

func writeJSONAtomic(path string, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	return atomicfile.Write(path, buf.Bytes(), 0o644)
}

func writeJSONLAtomic(path string, rows []map[string]any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return fmt.Errorf("encode %s: %w", path, err)
		}
	}
	return atomicfile.Write(path, buf.Bytes(), 0o644)
}
