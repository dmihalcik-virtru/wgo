package review

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/dmihalcik-virtru/wgo/internal/atomicfile"
)

const (
	minSliceItems = 3
	minPRsToKeep  = 5
	maxSliceItems = 40
	maxSliceBytes = 120_000
)

var (
	bands           = []string{"L", "M", "H", "XL"}
	bandIndex       = map[string]int{"L": 0, "M": 1, "H": 2, "XL": 3}
	outcomeRank     = map[string]int{"shipped": 0, "shipped-with-rework": 1, "in-flight": 2, "stalled": 3, "reverted": 4, "abandoned": 5}
	doneResolutions = map[string]bool{"Done": true, "Fixed": true, "Resolved": true, "Complete": true, "Completed": true}
	slugRe          = regexp.MustCompile(`[^a-z0-9]+`)
	trimDropKeys    = map[string]bool{"node_id": true, "body_excerpt": true, "cross_refs": true, "description": true}
)

// SliceOptions configures a `wgo review slice` run.
type SliceOptions struct {
	RunDir     string
	Focus      string
	FocusLimit int
	ReuseCards bool
	Bots       *BotMatcher
	Warnf      func(string, ...any)
}

// SliceResult is the JSON summary printed by `wgo review slice`.
type SliceResult struct {
	Slices        int              `json:"slices,omitempty"`
	WorkItems     int              `json:"work_items,omitempty"`
	Index         string           `json:"index,omitempty"`
	ReviewDigests []string         `json:"review_digests,omitempty"`
	ReusedCards   int              `json:"reused_cards,omitempty"`
	CachedCards   int              `json:"cached_cards,omitempty"`
	FocusFile     string           `json:"focus_file,omitempty"`
	Matched       int              `json:"matched,omitempty"`
	Entries       []SliceIndexItem `json:"-"`
}

// WorkItem is a connected component of ledger records sharing a primary ticket
// or stacked-PR chain.
type WorkItem struct {
	ID                string           `json:"id"`
	Title             string           `json:"title"`
	Kinds             map[string]int   `json:"kinds"`
	Repos             []string         `json:"repos"`
	Tickets           []string         `json:"tickets"`
	Epic              *string          `json:"epic"`
	EpicSummary       *string          `json:"epic_summary"`
	Components        []string         `json:"components"`
	Labels            []string         `json:"labels"`
	Start             *string          `json:"start"`
	End               *string          `json:"end"`
	Complexity        string           `json:"complexity"`
	ComplexityDrivers []string         `json:"complexity_drivers"`
	Churn             int              `json:"churn"`
	StoryPoints       *float64         `json:"story_points"`
	Outcome           string           `json:"outcome"`
	Reviewers         []string         `json:"reviewers"`
	DownstreamOthers  []string         `json:"downstream_others"`
	Members           []map[string]any `json:"members"`
}

// SliceSummary holds per-slice aggregate counts for slices/index.json.
type SliceSummary struct {
	Items       int            `json:"items"`
	PRs         int            `json:"prs"`
	Jira        int            `json:"jira"`
	Repos       []string       `json:"repos"`
	Span        []string       `json:"span"`
	Complexity  map[string]int `json:"complexity"`
	Outcomes    map[string]int `json:"outcomes"`
	Churn       int            `json:"churn"`
	StoryPoints *float64       `json:"story_points"`
	Weight      int            `json:"weight"`
}

// Slice is one analyst-sized file under <run>/slices/<id>.json.
type Slice struct {
	ID          string       `json:"id"`
	Basis       string       `json:"basis"`
	Org         string       `json:"org"`
	EpicSummary string       `json:"epic_summary,omitempty"`
	Hash        string       `json:"hash"`
	Summary     SliceSummary `json:"summary"`
	Items       []WorkItem   `json:"items"`
}

// SliceIndexItem is one entry in <run>/slices/index.json.
type SliceIndexItem struct {
	ID          string       `json:"id"`
	Basis       string       `json:"basis"`
	Org         string       `json:"org"`
	EpicSummary *string      `json:"epic_summary"`
	Hash        string       `json:"hash"`
	CardCached  bool         `json:"card_cached,omitempty"`
	Summary     SliceSummary `json:"summary"`
}

// SliceRun groups a collected run directory into work items, slices, per-org
// review digests, and stats (or a single focus file when opts.Focus is set).
func SliceRun(opts SliceOptions) (*SliceResult, error) {
	if opts.RunDir == "" {
		return nil, fmt.Errorf("review slice: RunDir is required")
	}
	if opts.FocusLimit <= 0 {
		opts.FocusLimit = 15
	}
	bots := opts.Bots
	if bots == nil {
		bots = DefaultBotMatcher()
	}

	ledger, err := readRawLedger(filepath.Join(opts.RunDir, "ledger.jsonl"))
	if err != nil {
		return nil, err
	}
	var people People
	if !readJSONFile(filepath.Join(opts.RunDir, "people.json"), &people) && opts.Warnf != nil {
		opts.Warnf("warning: %s missing; numbers that depend on it read as 0", filepath.Join(opts.RunDir, "people.json"))
	}
	var coverage map[string]any
	if !readJSONFile(filepath.Join(opts.RunDir, "coverage.json"), &coverage) {
		coverage = map[string]any{}
		if opts.Warnf != nil {
			opts.Warnf("warning: %s missing; numbers that depend on it read as 0", filepath.Join(opts.RunDir, "coverage.json"))
		}
	}

	items := BuildItems(ledger)
	outDir := filepath.Join(opts.RunDir, "slices")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("create slices dir: %w", err)
	}

	if strings.TrimSpace(opts.Focus) != "" {
		return writeFocusSlice(outDir, items, opts.Focus, opts.FocusLimit)
	}

	// Remove stale non-focus slices.
	if entries, err := os.ReadDir(outDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") && !strings.HasPrefix(e.Name(), "focus-") {
				_ = os.Remove(filepath.Join(outDir, e.Name()))
			}
		}
	}

	// Write per-org review digests, clearing stale ones first.
	rdir := filepath.Join(opts.RunDir, "reviews")
	if err := os.MkdirAll(rdir, 0o755); err != nil {
		return nil, fmt.Errorf("create reviews dir: %w", err)
	}
	if entries, err := os.ReadDir(rdir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
				_ = os.Remove(filepath.Join(rdir, e.Name()))
			}
		}
	}
	digests := BuildReviewDigests(ledger, people, bots)
	var digestNames []string
	for _, org := range sortedMapKeys(digests) {
		name := org + ".json"
		if err := writeJSONAtomic(filepath.Join(rdir, name), digests[org]); err != nil {
			return nil, err
		}
		digestNames = append(digestNames, name)
	}
	if digestNames == nil {
		digestNames = []string{}
	}

	slicesMap := BuildSlices(items, opts.Warnf)
	index := make([]SliceIndexItem, 0, len(slicesMap))
	for _, sid := range sortedMapKeys(slicesMap) {
		s := slicesMap[sid]
		sort.Slice(s.Items, func(i, j int) bool {
			si, sj := derefStr(s.Items[i].Start), derefStr(s.Items[j].Start)
			if si != sj {
				return si < sj
			}
			return s.Items[i].ID < s.Items[j].ID
		})
		s.Summary = SummarizeSlice(s)
		s.Hash = sliceHash(s.Items)
		if err := writeJSONAtomic(filepath.Join(outDir, sid+".json"), s); err != nil {
			return nil, err
		}
		var epicSum *string
		if s.EpicSummary != "" {
			es := s.EpicSummary
			epicSum = &es
		}
		index = append(index, SliceIndexItem{
			ID:          s.ID,
			Basis:       s.Basis,
			Org:         s.Org,
			EpicSummary: epicSum,
			Hash:        s.Hash,
			Summary:     s.Summary,
		})
	}
	sort.Slice(index, func(i, j int) bool {
		if index[i].Summary.Weight != index[j].Summary.Weight {
			return index[i].Summary.Weight > index[j].Summary.Weight
		}
		return index[i].ID < index[j].ID
	})

	reused, cached := 0, 0
	if opts.ReuseCards {
		reused, cached = reuseMatchingCards(opts.RunDir, index)
	} else {
		cached = markExistingCards(opts.RunDir, index)
	}

	indexPath := filepath.Join(outDir, "index.json")
	if err := writeJSONAtomic(indexPath, index); err != nil {
		return nil, err
	}

	st := ComputeStats(ledger, items, people, coverage)
	if err := writeJSONAtomic(filepath.Join(opts.RunDir, "stats.json"), st); err != nil {
		return nil, err
	}

	return &SliceResult{
		Slices:        len(index),
		WorkItems:     intVal(st["work_items"]),
		Index:         indexPath,
		ReviewDigests: digestNames,
		ReusedCards:   reused,
		CachedCards:   cached,
		Entries:       index,
	}, nil
}

func writeFocusSlice(outDir string, items []WorkItem, focus string, limit int) (*SliceResult, error) {
	type hit struct {
		score int
		item  WorkItem
	}
	var hits []hit
	for _, it := range items {
		if it.Outcome == "review" {
			continue
		}
		if sc := FocusScore(it, focus); sc > 0 {
			hits = append(hits, hit{score: sc, item: it})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		bi, bj := bandIndex[hits[i].item.Complexity], bandIndex[hits[j].item.Complexity]
		if bi != bj {
			return bi > bj
		}
		si, sj := derefStr(hits[i].item.Start), derefStr(hits[j].item.Start)
		if si != sj {
			return si < sj
		}
		return hits[i].item.ID < hits[j].item.ID
	})

	deep := make([]WorkItem, 0, min(limit, len(hits)))
	also := []map[string]any{}
	for i, h := range hits {
		if i < limit {
			deep = append(deep, h.item)
		} else {
			also = append(also, map[string]any{
				"id":         h.item.ID,
				"title":      h.item.Title,
				"complexity": h.item.Complexity,
				"outcome":    h.item.Outcome,
				"start":      h.item.Start,
			})
		}
	}

	firstTerm, _, _ := strings.Cut(focus, ",")
	path := filepath.Join(outDir, "focus-"+slugifyReview(firstTerm)+".json")
	doc := map[string]any{
		"focus": focus,
		"deep":  deep,
		"also":  also,
	}
	if err := writeJSONAtomic(path, doc); err != nil {
		return nil, err
	}
	return &SliceResult{
		FocusFile: path,
		Matched:   len(hits),
	}, nil
}

// ---------------------------------------------------------------- DSU & work items

type dsu struct {
	p map[string]string
}

func newDSU() *dsu { return &dsu{p: map[string]string{}} }

func (d *dsu) find(x string) string {
	if _, ok := d.p[x]; !ok {
		d.p[x] = x
		return x
	}
	for d.p[x] != x {
		d.p[x] = d.p[d.p[x]]
		x = d.p[x]
	}
	return x
}

func (d *dsu) union(a, b string) {
	d.p[d.find(a)] = d.find(b)
}

func recordID(r map[string]any) string {
	if r["kind"] == "jira" {
		if k, _ := r["key"].(string); k != "" {
			return k
		}
	}
	u, _ := r["url"].(string)
	return u
}

func isTrunkBranch(branch string) bool {
	return defaultBranches[branch] || strings.HasPrefix(branch, "release/")
}

// BuildItems groups raw ledger rows into work items linked by primary ticket
// key or stacked-PR base chains.
func BuildItems(ledger []map[string]any) []WorkItem {
	ds := newDSU()
	byID := map[string]map[string]any{}
	type repoHead struct{ repo, branch string }
	heads := map[repoHead]string{}

	for _, r := range ledger {
		id := recordID(r)
		byID[id] = r
		ds.find(id)
		if r["kind"] == "pr_authored" {
			head, _ := r["head"].(string)
			repo, _ := r["repo"].(string)
			if head != "" && !isTrunkBranch(head) {
				heads[repoHead{repo, head}] = id
			}
		}
	}
	for _, r := range ledger {
		kind, _ := r["kind"].(string)
		if kind == "pr_reviewed" || kind == "pr_commented" || kind == "issue_commented" {
			continue
		}
		id := recordID(r)
		if tix := stringSlice(r["tickets"]); len(tix) > 0 {
			target := "ticket:" + tix[0]
			if _, ok := byID[tix[0]]; ok {
				target = tix[0]
			}
			ds.union(id, target)
		}
		if kind == "pr_authored" {
			repo, _ := r["repo"].(string)
			base, _ := r["base"].(string)
			if parentID, ok := heads[repoHead{repo, base}]; ok {
				ds.union(id, parentID)
			}
		}
	}

	groups := map[string][]map[string]any{}
	var order []string
	for _, r := range ledger {
		root := ds.find(recordID(r))
		if _, seen := groups[root]; !seen {
			order = append(order, root)
		}
		groups[root] = append(groups[root], r)
	}

	items := make([]WorkItem, 0, len(order))
	for _, root := range order {
		items = append(items, SummarizeItem(groups[root]))
	}
	return items
}

// SummarizeItem rolls up a group of linked ledger records into one WorkItem.
func SummarizeItem(members []map[string]any) WorkItem {
	var prs, jiras, reviews []map[string]any
	kinds := map[string]int{}
	for _, m := range members {
		k, _ := m["kind"].(string)
		kinds[k]++
		switch k {
		case "pr_authored":
			prs = append(prs, m)
		case "jira":
			jiras = append(jiras, m)
		case "pr_reviewed", "pr_commented", "issue_commented":
			reviews = append(reviews, m)
		}
	}

	primaryCount := map[string]int{}
	for _, p := range prs {
		if tix := stringSlice(p["tickets"]); len(tix) > 0 {
			primaryCount[tix[0]]++
		}
	}
	sort.SliceStable(jiras, func(i, j int) bool {
		ki, _ := jiras[i]["key"].(string)
		kj, _ := jiras[j]["key"].(string)
		if primaryCount[ki] != primaryCount[kj] {
			return primaryCount[ki] > primaryCount[kj]
		}
		li := isLinkedOnly(stringSlice(jiras[i]["signals"]))
		lj := isLinkedOnly(stringSlice(jiras[j]["signals"]))
		if li != lj {
			return !li
		}
		return ki < kj
	})

	var anchor map[string]any
	switch {
	case len(jiras) > 0:
		anchor = jiras[0]
	case len(prs) > 0:
		sortedPRs := append([]map[string]any{}, prs...)
		sort.SliceStable(sortedPRs, func(i, j int) bool {
			return intVal(sortedPRs[i]["complexity_score"]) > intVal(sortedPRs[j]["complexity_score"])
		})
		anchor = sortedPRs[0]
	default:
		anchor = members[0]
	}

	var dates, ends []string
	repoSet := map[string]bool{}
	ticketSet := map[string]bool{}
	labelSet := map[string]bool{}
	compSet := map[string]bool{}
	revSet := map[string]bool{}
	downSet := map[string]bool{}
	for _, m := range members {
		if s, _ := m["created"].(string); s != "" {
			dates = append(dates, s)
		}
		if s, _ := m["merged"].(string); s != "" {
			ends = append(ends, s)
		} else if s, _ := m["resolved"].(string); s != "" {
			ends = append(ends, s)
		}
		if repo, _ := m["repo"].(string); repo != "" {
			repoSet[repo] = true
		}
		for _, t := range stringSlice(m["tickets"]) {
			ticketSet[t] = true
		}
		for _, l := range stringSlice(m["labels"]) {
			labelSet[l] = true
		}
	}
	for _, j := range jiras {
		if k, _ := j["key"].(string); k != "" {
			ticketSet[k] = true
		}
		for _, c := range stringSlice(j["components"]) {
			compSet[c] = true
		}
	}

	band := 0
	banded := 0
	var drivers []string
	churn := 0
	for _, p := range prs {
		churn += intVal(p["additions"]) + intVal(p["deletions"])
		if b, _ := p["complexity"].(string); b != "" {
			banded++
			if idx, ok := bandIndex[b]; ok && idx > band {
				band = idx
			}
			drivers = append(drivers, stringSlice(p["complexity_drivers"])...)
		}
		if revs, ok := p["reviewers"].(map[string]any); ok {
			for login := range revs {
				revSet[login] = true
			}
		} else if revs, ok := p["reviewers"].(map[string]map[string]int); ok {
			for login := range revs {
				revSet[login] = true
			}
		}
		for _, d := range stringSlice(p["downstream_others"]) {
			downSet[d] = true
		}
	}
	if banded < len(prs) {
		drivers = append(drivers, fmt.Sprintf("%d PRs not enriched", len(prs)-banded))
	}

	spSum := 0.0
	for _, j := range jiras {
		spSum += floatVal(j["story_points"])
	}
	repos := sortedBoolKeys(repoSet)
	if len(prs) >= 4 || len(repos) >= 2 {
		if band < 3 {
			band++
		}
		drivers = append(drivers, fmt.Sprintf("%d PRs across %d repos", len(prs), len(repos)))
	}
	if spSum >= 8 && band < 2 {
		band = 2
		drivers = append(drivers, fmt.Sprintf("%g story points", spSum))
	}
	if len(drivers) > 8 {
		drivers = drivers[:8]
	}
	if drivers == nil {
		drivers = []string{}
	}

	worked := func(j map[string]any) bool {
		for _, sig := range stringSlice(j["signals"]) {
			if sig == "resolved" || sig == "transitioned" {
				return true
			}
		}
		return false
	}
	mineDone := false
	anyDone := false
	anyWorked := false
	anyWorkedRes := false
	for _, j := range jiras {
		res, _ := j["resolution"].(string)
		w := worked(j)
		if w {
			anyWorked = true
			if res != "" {
				anyWorkedRes = true
			}
		}
		if doneResolutions[res] {
			anyDone = true
			if w {
				mineDone = true
			}
		}
	}
	anyMerged := false
	rework := false
	for _, p := range prs {
		if m, _ := p["merged"].(string); m != "" {
			anyMerged = true
		}
		oc, _ := p["outcome"].(string)
		if oc == "shipped-with-rework" || oc == "reverted" {
			rework = true
		}
	}
	linkedDone := anyDone && anyMerged

	var outcome string
	switch {
	case mineDone || linkedDone:
		if rework {
			outcome = "shipped-with-rework"
		} else {
			outcome = "shipped"
		}
	case len(prs) > 0:
		bestRank := 999
		bestOut := "in-flight"
		for _, p := range prs {
			oc, _ := p["outcome"].(string)
			r, ok := outcomeRank[oc]
			if !ok {
				r = 998
			}
			if r < bestRank {
				bestRank = r
				bestOut = oc
			}
		}
		if bestOut == "shipped" && rework {
			bestOut = "shipped-with-rework"
		}
		outcome = bestOut
	case len(jiras) > 0 && !anyWorked:
		outcome = "filed"
	case anyWorkedRes:
		outcome = "abandoned"
	case len(jiras) > 0:
		outcome = "in-flight"
	case len(reviews) > 0:
		outcome = "review"
	default:
		if members[0]["kind"] == "release" {
			outcome = "shipped"
		} else {
			outcome = "n/a"
		}
	}

	epicCounts := map[string]int{}
	for _, j := range jiras {
		var ek string
		if j["type"] == "Epic" {
			ek, _ = j["key"].(string)
		} else {
			ek, _ = j["parent"].(string)
		}
		if ek != "" {
			epicCounts[ek]++
		}
	}
	var epic *string
	var epicSummary *string
	if len(epicCounts) > 0 {
		bestKey := ""
		bestCnt := -1
		for _, k := range sortedMapKeys(epicCounts) {
			if epicCounts[k] > bestCnt {
				bestCnt = epicCounts[k]
				bestKey = k
			}
		}
		epic = &bestKey
		for _, j := range jiras {
			jk, _ := j["key"].(string)
			jp, _ := j["parent"].(string)
			if jk == bestKey {
				if s, _ := j["summary"].(string); s != "" {
					epicSummary = &s
					break
				}
			} else if jp == bestKey {
				if s, _ := j["parent_summary"].(string); s != "" {
					epicSummary = &s
					break
				}
			}
		}
	}

	sort.Strings(dates)
	sort.Strings(ends)
	var startPtr, endPtr *string
	if len(dates) > 0 {
		s := dates[0]
		startPtr = &s
	}
	if len(ends) > 0 {
		e := ends[len(ends)-1]
		endPtr = &e
	}
	var spPtr *float64
	if spSum != 0 {
		spPtr = &spSum
	}
	title, _ := anchor["title"].(string)
	if title == "" {
		title, _ = anchor["summary"].(string)
	}

	trimmed := make([]map[string]any, 0, len(members))
	for _, m := range members {
		trimmed = append(trimmed, trimRecord(m))
	}

	return WorkItem{
		ID:                recordID(anchor),
		Title:             title,
		Kinds:             kinds,
		Repos:             repos,
		Tickets:           sortedBoolKeys(ticketSet),
		Epic:              epic,
		EpicSummary:       epicSummary,
		Components:        sortedBoolKeys(compSet),
		Labels:            sortedBoolKeys(labelSet),
		Start:             startPtr,
		End:               endPtr,
		Complexity:        bands[band],
		ComplexityDrivers: drivers,
		Churn:             churn,
		StoryPoints:       spPtr,
		Outcome:           outcome,
		Reviewers:         sortedBoolKeys(revSet),
		DownstreamOthers:  sortedBoolKeys(downSet),
		Members:           trimmed,
	}
}

func trimRecord(r map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range r {
		if trimDropKeys[k] || isEmptyValue(v) {
			continue
		}
		out[k] = v
	}
	if s, _ := r["body_excerpt"].(string); s != "" {
		out["body"] = excerptText(s, 400)
	}
	if s, _ := r["description"].(string); s != "" {
		out["description"] = excerptText(s, 400)
	}
	if xrefs, ok := r["cross_refs"].([]any); ok && len(xrefs) > 0 {
		n := min(6, len(xrefs))
		slim := make([]map[string]any, 0, n)
		for _, xr := range xrefs[:n] {
			if m, ok := xr.(map[string]any); ok {
				slim = append(slim, map[string]any{
					"url":    m["url"],
					"author": m["author"],
					"title":  m["title"],
				})
			}
		}
		out["cross_refs"] = slim
	}
	return out
}

func isEmptyValue(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case []string:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// ---------------------------------------------------------------- slicing

func sliceKey(it WorkItem) (sid, basis, org string) {
	org = "jira"
	if len(it.Repos) > 0 {
		if o, _, ok := strings.Cut(it.Repos[0], "/"); ok {
			org = o
		}
	}
	if it.Epic != nil && *it.Epic != "" {
		return "epic-" + *it.Epic, "epic", org
	}
	if len(it.Components) > 0 {
		return "component-" + slugifyReview(it.Components[0]), "component", org
	}
	if len(it.Repos) > 0 {
		return "repo-" + slugifyReview(it.Repos[0]), "repo", org
	}
	return "jira-unparented", "jira", org
}

func slugifyReview(s string) string {
	s = slugRe.ReplaceAllString(strings.ToLower(s), "-")
	s = strings.Trim(s, "-")
	if len(s) > 48 {
		s = s[:48]
	}
	return s
}

func quarterOf(ts string) string {
	if len(ts) < 7 {
		return "0000-Q1"
	}
	m, err := strconv.Atoi(ts[5:7])
	if err != nil || m < 1 || m > 12 {
		return ts[:4] + "-Q1"
	}
	return fmt.Sprintf("%s-Q%d", ts[:4], (m-1)/3+1)
}

func monthOf(ts string) string {
	if len(ts) < 7 {
		return "0000-01"
	}
	return ts[:7]
}

func itemsTooBig(its []WorkItem) bool {
	if len(its) > maxSliceItems {
		return true
	}
	b, _ := json.Marshal(its)
	return len(b) > maxSliceBytes
}

// BuildSlices groups work items into analyst-sized slices, folding tiny slices
// into <org>-misc and splitting oversized ones by quarter then month.
func BuildSlices(items []WorkItem, warnf func(string, ...any)) map[string]*Slice {
	slices := map[string]*Slice{}
	for _, it := range items {
		if it.Outcome == "review" {
			continue
		}
		sid, basis, org := sliceKey(it)
		s := slices[sid]
		if s == nil {
			s = &Slice{ID: sid, Basis: basis, Org: org}
			slices[sid] = s
		}
		s.Items = append(s.Items, it)
		if basis == "epic" && it.EpicSummary != nil && *it.EpicSummary != "" {
			s.EpicSummary = *it.EpicSummary
		}
	}

	var small []string
	for sid, s := range slices {
		prs := 0
		for _, it := range s.Items {
			prs += it.Kinds["pr_authored"]
		}
		if len(s.Items) < minSliceItems && prs < minPRsToKeep {
			small = append(small, sid)
		}
	}
	sort.Strings(small)
	for _, sid := range small {
		s := slices[sid]
		delete(slices, sid)
		miscID := s.Org + "-misc"
		misc := slices[miscID]
		if misc == nil {
			misc = &Slice{ID: miscID, Basis: "misc", Org: s.Org}
			slices[miscID] = misc
		}
		misc.Items = append(misc.Items, s.Items...)
	}

	var oversized []string
	for sid, s := range slices {
		if itemsTooBig(s.Items) {
			oversized = append(oversized, sid)
		}
	}
	sort.Strings(oversized)
	for _, sid := range oversized {
		s := slices[sid]
		delete(slices, sid)
		var parts map[string][]WorkItem
		for idx, bucketFn := range []func(string) string{quarterOf, monthOf} {
			parts = map[string][]WorkItem{}
			for _, it := range s.Items {
				ts := derefStr(it.Start)
				if ts == "" {
					ts = "0000-01"
				}
				b := bucketFn(ts)
				parts[b] = append(parts[b], it)
			}
			anyBig := false
			for _, v := range parts {
				if itemsTooBig(v) {
					anyBig = true
					break
				}
			}
			if !anyBig || idx == 1 {
				break
			}
		}
		for _, b := range sortedMapKeys(parts) {
			its := parts[b]
			nsid := sid + "-" + b
			slices[nsid] = &Slice{
				ID:          nsid,
				Basis:       s.Basis,
				Org:         s.Org,
				EpicSummary: s.EpicSummary,
				Items:       its,
			}
			if itemsTooBig(its) && warnf != nil {
				warnf("warning: slice %s is still over %d items or %d bytes", nsid, maxSliceItems, maxSliceBytes)
			}
		}
	}
	return slices
}

// SummarizeSlice computes the headline metrics for one slice.
func SummarizeSlice(s *Slice) SliceSummary {
	var starts []string
	repoSet := map[string]bool{}
	compCounts := map[string]int{}
	outCounts := map[string]int{}
	prs, jiras, churn, weight := 0, 0, 0, 0
	spSum := 0.0
	for _, it := range s.Items {
		if st := derefStr(it.Start); st != "" {
			starts = append(starts, st)
		}
		prs += it.Kinds["pr_authored"]
		jiras += it.Kinds["jira"]
		for _, r := range it.Repos {
			repoSet[r] = true
		}
		compCounts[it.Complexity]++
		outCounts[it.Outcome]++
		churn += it.Churn
		if it.StoryPoints != nil {
			spSum += *it.StoryPoints
		}
		weight += bandIndex[it.Complexity] + 1
	}
	sort.Strings(starts)
	var span []string
	if len(starts) > 0 {
		a, b := starts[0], starts[len(starts)-1]
		if len(a) >= 10 {
			a = a[:10]
		}
		if len(b) >= 10 {
			b = b[:10]
		}
		span = []string{a, b}
	}
	var spPtr *float64
	if spSum != 0 {
		spPtr = &spSum
	}
	return SliceSummary{
		Items:       len(s.Items),
		PRs:         prs,
		Jira:        jiras,
		Repos:       sortedBoolKeys(repoSet),
		Span:        span,
		Complexity:  compCounts,
		Outcomes:    outCounts,
		Churn:       churn,
		StoryPoints: spPtr,
		Weight:      weight,
	}
}

func sliceHash(items []WorkItem) string {
	// Go's encoding/json sorts map keys deterministically, so marshaling items
	// produces a stable hash for identical slice contents.
	b, _ := json.Marshal(items)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:16]
}

// ---------------------------------------------------------------- card cache reuse

func readCardHash(path string) (string, bool) {
	var card struct {
		Hash string `json:"hash"`
	}
	if !readJSONFile(path, &card) || card.Hash == "" {
		return "", false
	}
	return card.Hash, true
}

func markExistingCards(runDir string, index []SliceIndexItem) int {
	cached := 0
	for i := range index {
		h, ok := readCardHash(filepath.Join(runDir, "cards", index[i].ID+".json"))
		if ok && h == index[i].Hash {
			index[i].CardCached = true
			cached++
		}
	}
	return cached
}

// reuseMatchingCards copies unchanged cards/<id>.json from earlier sibling runs
// of the same period (e.g. "2026-to-*") into runDir/cards/ and marks cached
// slices in index.
func reuseMatchingCards(runDir string, index []SliceIndexItem) (reused, cached int) {
	absRun, err := filepath.Abs(runDir)
	if err != nil {
		absRun = runDir
	}
	label := filepath.Base(absRun)
	parent := filepath.Dir(absRun)

	prefix := label
	if base, _, ok := strings.Cut(label, "-to-"); ok && base != "" {
		prefix = base + "-to-"
	}

	type cand struct {
		dir string
		mod int64
	}
	var candidates []cand
	if entries, err := os.ReadDir(parent); err == nil {
		for _, e := range entries {
			if !e.IsDir() || e.Name() == label || !strings.HasPrefix(e.Name(), prefix) {
				continue
			}
			if fi, err := e.Info(); err == nil {
				candidates = append(candidates, cand{
					dir: filepath.Join(parent, e.Name()),
					mod: fi.ModTime().UnixNano(),
				})
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].mod > candidates[j].mod })

	for i := range index {
		dst := filepath.Join(absRun, "cards", index[i].ID+".json")
		if h, ok := readCardHash(dst); ok && h == index[i].Hash {
			index[i].CardCached = true
			cached++
			continue
		}
		for _, c := range candidates {
			src := filepath.Join(c.dir, "cards", index[i].ID+".json")
			if h, ok := readCardHash(src); ok && h == index[i].Hash {
				if raw, err := os.ReadFile(src); err == nil {
					if err := atomicfile.Write(dst, raw, 0o644); err == nil {
						index[i].CardCached = true
						reused++
						cached++
						break
					}
				}
			}
		}
	}
	return reused, cached
}

// ---------------------------------------------------------------- review digests & stats

// BuildReviewDigests builds per-org digests of reviews and discussions on
// other people's work (`reviews/<org>.json`).
func BuildReviewDigests(ledger []map[string]any, people People, bots *BotMatcher) map[string]map[string]any {
	if bots == nil {
		bots = DefaultBotMatcher()
	}
	byOrg := map[string][]map[string]any{}
	for _, r := range ledger {
		kind, _ := r["kind"].(string)
		if kind == "pr_reviewed" || kind == "pr_commented" || kind == "issue_commented" {
			repo, _ := r["repo"].(string)
			org, _, _ := strings.Cut(repo, "/")
			byOrg[org] = append(byOrg[org], r)
		}
	}

	out := map[string]map[string]any{}
	for org, rs := range byOrg {
		var reviews []map[string]any
		authors := map[string]int{}
		byRepo := map[string]int{}
		byMonth := map[string]int{}
		states := map[string]int{}
		reviewComments := 0
		var discussed []map[string]any

		for _, r := range rs {
			if a, _ := r["author"].(string); a != "" {
				authors[a]++
			}
			if repo, _ := r["repo"].(string); repo != "" {
				byRepo[repo]++
			}
			ts, _ := r["first_review"].(string)
			if ts == "" {
				ts, _ = r["created"].(string)
			}
			if len(ts) >= 7 {
				byMonth[ts[:7]]++
			}
			if r["kind"] == "pr_reviewed" {
				reviews = append(reviews, r)
				reviewComments += intVal(r["my_review_comments"])
				if stMap, ok := r["my_review_states"].(map[string]any); ok {
					for k, v := range stMap {
						states[k] += intVal(v)
					}
				}
			} else if len(discussed) < 20 {
				discussed = append(discussed, map[string]any{
					"url":    r["url"],
					"title":  r["title"],
					"author": r["author"],
				})
			}
		}
		if discussed == nil {
			discussed = []map[string]any{}
		}

		prSize := func(r map[string]any) int {
			return intVal(r["additions"]) + intVal(r["deletions"])
		}
		sort.SliceStable(reviews, func(i, j int) bool {
			ci, cj := intVal(reviews[i]["my_review_comments"]), intVal(reviews[j]["my_review_comments"])
			if ci != cj {
				return ci > cj
			}
			return prSize(reviews[i]) > prSize(reviews[j])
		})
		heaviest := make([]map[string]any, 0, min(15, len(reviews)))
		for _, r := range reviews[:min(15, len(reviews))] {
			heaviest = append(heaviest, map[string]any{
				"url":                r["url"],
				"title":              r["title"],
				"author":             r["author"],
				"my_review_comments": r["my_review_comments"],
				"my_review_states":   r["my_review_states"],
				"lines":              prSize(r),
			})
		}

		byAuthor := make([]map[string]any, 0, min(20, len(authors)))
		for _, kv := range topCounts(authors, 20) {
			teams := people.Teams[kv.key]
			if teams == nil {
				teams = []string{}
			}
			byAuthor = append(byAuthor, map[string]any{
				"login": kv.key,
				"n":     kv.n,
				"teams": teams,
				"bot":   bots.Match(kv.key),
			})
		}

		topRepos := map[string]int{}
		for _, kv := range topCounts(byRepo, 15) {
			topRepos[kv.key] = kv.n
		}

		out[org] = map[string]any{
			"org":             org,
			"reviews":         len(reviews),
			"discussions":     len(rs) - len(reviews),
			"review_comments": reviewComments,
			"states":          states,
			"by_repo":         topRepos,
			"by_author":       byAuthor,
			"by_month":        byMonth,
			"heaviest":        heaviest,
			"discussed":       discussed,
		}
	}
	return out
}

// ComputeStats computes headline stats for <run>/stats.json.
func ComputeStats(ledger []map[string]any, items []WorkItem, people People, coverage map[string]any) map[string]any {
	var prs, merged []map[string]any
	var cycles []float64
	prsOpen, prsClosedUnmerged := 0, 0
	linesMerged := 0
	repoSet := map[string]bool{}
	orgSet := map[string]bool{}
	reviewsGiven, reviewComments, discussions, issuesFiled, releasesCount := 0, 0, 0, 0, 0
	jiraResolvedDone, jiraReported := 0, 0
	spResolved := 0.0
	prsReverted, prsWithFollowup, prsBuiltOn := 0, 0, 0

	for _, r := range ledger {
		kind, _ := r["kind"].(string)
		switch kind {
		case "pr_authored":
			prs = append(prs, r)
			if repo, _ := r["repo"].(string); repo != "" {
				repoSet[repo] = true
				if org, _, ok := strings.Cut(repo, "/"); ok {
					orgSet[org] = true
				}
			}
			mStr, _ := r["merged"].(string)
			if mStr != "" {
				merged = append(merged, r)
				linesMerged += intVal(r["additions"]) + intVal(r["deletions"])
				if ch, ok := optionalFloat(r["cycle_hours"]); ok {
					cycles = append(cycles, ch)
				}
			}
			st, _ := r["state"].(string)
			if st == "open" {
				prsOpen++
			} else if st == "closed" && mStr == "" {
				prsClosedUnmerged++
			}
			if rev, _ := r["reverted"].(bool); rev {
				prsReverted++
			}
			if len(stringSlice(r["followup_fixes"])) > 0 {
				prsWithFollowup++
			}
			if len(stringSlice(r["downstream_others"])) > 0 {
				prsBuiltOn++
			}
		case "pr_reviewed":
			reviewsGiven++
			reviewComments += intVal(r["my_review_comments"])
		case "pr_commented", "issue_commented":
			discussions++
		case "issue_filed":
			issuesFiled++
		case "release":
			releasesCount++
		case "jira":
			sigs := stringSlice(r["signals"])
			res, _ := r["resolution"].(string)
			if containsStr(sigs, "resolved") && doneResolutions[res] {
				jiraResolvedDone++
				spResolved += floatVal(r["story_points"])
			}
			if containsStr(sigs, "reported") {
				jiraReported++
			}
		}
	}

	workByComp := map[string]int{}
	workByOutcome := map[string]int{}
	shippedByComp := map[string]int{}
	workCount := 0
	for _, it := range items {
		if it.Outcome == "review" {
			continue
		}
		workCount++
		workByComp[it.Complexity]++
		workByOutcome[it.Outcome]++
		if it.Outcome == "shipped" || it.Outcome == "shipped-with-rework" {
			shippedByComp[it.Complexity]++
		}
	}

	myTeams := map[string]bool{}
	for _, t := range people.MyTeams {
		myTeams[t] = true
	}
	outside := 0
	for login := range people.Counterparts {
		ts := people.Teams[login]
		if len(ts) == 0 {
			continue
		}
		shared := false
		for _, t := range ts {
			if myTeams[t] {
				shared = true
				break
			}
		}
		if !shared {
			outside++
		}
	}

	var failedMonths []string
	if fm, ok := coverage["failed_months"].(map[string]any); ok {
		for k := range fm {
			failedMonths = append(failedMonths, k)
		}
		sort.Strings(failedMonths)
	}
	if failedMonths == nil {
		failedMonths = []string{}
	}

	return map[string]any{
		"prs_authored":                   len(prs),
		"prs_merged":                     len(merged),
		"prs_open":                       prsOpen,
		"prs_closed_unmerged":            prsClosedUnmerged,
		"median_cycle_hours":             medianRounded(cycles),
		"p90_cycle_hours":                p90Rounded(cycles),
		"lines_changed_merged":           linesMerged,
		"repos":                          len(repoSet),
		"orgs":                           sortedBoolKeys(orgSet),
		"reviews_given":                  reviewsGiven,
		"review_comments_given":          reviewComments,
		"discussions":                    discussions,
		"issues_filed":                   issuesFiled,
		"releases":                       releasesCount,
		"jira_resolved_done":             jiraResolvedDone,
		"story_points_resolved":          spResolved,
		"jira_reported":                  jiraReported,
		"prs_reverted":                   prsReverted,
		"prs_with_followup_fixes":        prsWithFollowup,
		"work_items":                     workCount,
		"work_items_by_complexity":       workByComp,
		"work_items_by_outcome":          workByOutcome,
		"shipped_by_complexity":          shippedByComp,
		"collaborators":                  len(people.Counterparts),
		"collaborators_outside_my_teams": outside,
		"prs_built_on_by_others":         prsBuiltOn,
		"data_errors":                    sliceLen(coverage["errors"]),
		"truncated":                      sliceLen(coverage["truncation"]),
		"unenriched_prs":                 sliceLen(coverage["unenriched"]),
		"failed_months":                  failedMonths,
	}
}

// FocusScore returns how many comma-separated terms in needle match item (where
// a term matches when every whitespace-delimited word appears as a
// case-insensitive substring in the item's metadata or members).
func FocusScore(item WorkItem, needle string) int {
	var parts []string
	parts = append(parts, item.Title, derefStr(item.Epic), derefStr(item.EpicSummary))
	parts = append(parts, item.Tickets...)
	parts = append(parts, item.Repos...)
	parts = append(parts, item.Components...)
	parts = append(parts, item.Labels...)
	for _, m := range item.Members {
		if p, _ := m["parent"].(string); p != "" {
			parts = append(parts, p)
		}
		t, _ := m["title"].(string)
		b, _ := m["body"].(string)
		desc, _ := m["description"].(string)
		parts = append(parts, t, b, desc)
	}
	hay := strings.ToLower(strings.Join(parts, " "))

	matches := 0
	for _, rawTerm := range strings.Split(strings.ToLower(needle), ",") {
		words := strings.Fields(rawTerm)
		if len(words) == 0 {
			continue
		}
		ok := true
		for _, w := range words {
			if !strings.Contains(hay, w) {
				ok = false
				break
			}
		}
		if ok {
			matches++
		}
	}
	return matches
}

// ---------------------------------------------------------------- small helpers

func readRawLedger(path string) ([]map[string]any, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open ledger: %w (is this a year-in-review run directory?)", err)
	}
	defer func() { _ = f.Close() }()

	var rows []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	line := 0
	for sc.Scan() {
		line++
		if len(sc.Bytes()) == 0 {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, line, err)
		}
		rows = append(rows, row)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read %s after line %d: %w", path, line, err)
	}
	return rows, nil
}

func isLinkedOnly(sigs []string) bool {
	return len(sigs) == 1 && sigs[0] == "linked"
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func optionalFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

func floatVal(v any) float64 {
	f, _ := optionalFloat(v)
	return f
}

func sliceLen(v any) int {
	switch s := v.(type) {
	case []any:
		return len(s)
	case []string:
		return len(s)
	default:
		return 0
	}
}

type countKV struct {
	key string
	n   int
}

func topCounts(m map[string]int, limit int) []countKV {
	list := make([]countKV, 0, len(m))
	for k, n := range m {
		list = append(list, countKV{k, n})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].n != list[j].n {
			return list[i].n > list[j].n
		}
		return list[i].key < list[j].key
	})
	if len(list) > limit {
		list = list[:limit]
	}
	return list
}

func medianRounded(xs []float64) *float64 {
	if len(xs) == 0 {
		return nil
	}
	s := append([]float64{}, xs...)
	sort.Float64s(s)
	n := len(s)
	var m float64
	if n%2 == 1 {
		m = s[n/2]
	} else {
		m = (s[n/2-1] + s[n/2]) / 2
	}
	v := math.Round(m*10) / 10
	return &v
}

// p90Rounded computes the exclusive 9th decile matching Python's
// statistics.quantiles(cycles, n=10)[-1] when len >= 10.
func p90Rounded(xs []float64) *float64 {
	if len(xs) < 10 {
		return nil
	}
	s := append([]float64{}, xs...)
	sort.Float64s(s)
	n := len(s)
	m := n + 1
	idx := 9 * m / 10
	delta := (9 * m) % 10
	if idx < 1 {
		idx = 1
		delta = 0
	} else if idx >= n {
		idx = n - 1
		delta = 10
	}
	q := (s[idx-1]*float64(10-delta) + s[idx]*float64(delta)) / 10.0
	v := math.Round(q*10) / 10
	return &v
}
