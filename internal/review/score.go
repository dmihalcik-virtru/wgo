package review

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

var (
	ticketRe  = regexp.MustCompile(`\b([A-Z][A-Z0-9]{1,9}-\d+)\b`)
	ghIssueRe = regexp.MustCompile(`(?i)\bgh-(\d+)\b`)
	depBumpRe = regexp.MustCompile(`(?i)(chore\(deps|\bbump\b|renovate|dependabot|update dependenc)`)
	wsRe      = regexp.MustCompile(`\s+`)

	defaultBranches = map[string]bool{
		"main":    true,
		"master":  true,
		"develop": true,
		"trunk":   true,
	}
)

// TicketsIn extracts distinct Jira-shaped ticket keys (e.g. ABC-123) across
// texts, preserving first-seen order.
func TicketsIn(texts ...string) []string {
	seen := map[string]bool{}
	var found []string
	for _, t := range texts {
		for _, m := range ticketRe.FindAllStringSubmatch(t, -1) {
			key := m[1]
			if !seen[key] {
				seen[key] = true
				found = append(found, key)
			}
		}
	}
	if found == nil {
		return []string{}
	}
	return found
}

// GHIssueRefs extracts numeric GitHub issue references ("gh-123") from s.
func GHIssueRefs(s string) []string {
	var out []string
	for _, m := range ghIssueRe.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	if out == nil {
		return []string{}
	}
	return out
}

// ComplexityInput holds the per-PR signals for mechanical complexity scoring.
type ComplexityInput struct {
	Title            string
	Base             string
	Additions        int
	Deletions        int
	ChangedFiles     int
	Commits          int
	ReviewThreads    int
	ChangesRequested int
}

// Complexity computes the deterministic complexity band (L/M/H/XL), numeric
// score, and human-readable drivers for an authored PR.
func Complexity(pr ComplexityInput, sp *float64) (band string, score int, drivers []string) {
	drivers = []string{}
	churn := pr.Additions + pr.Deletions
	files := pr.ChangedFiles
	threads := pr.ReviewThreads + 2*pr.ChangesRequested

	type rule struct {
		val   int
		cuts  []int
		label string
	}
	for _, r := range []rule{
		{churn, []int{50, 250, 1000}, fmt.Sprintf("%d lines", churn)},
		{files, []int{5, 15, 40}, fmt.Sprintf("%d files", files)},
		{threads, []int{3, 10}, fmt.Sprintf("%d review threads/requests", threads)},
	} {
		pts := 0
		for _, c := range r.cuts {
			if r.val >= c {
				pts++
			}
		}
		if pts > 0 {
			score += pts
			drivers = append(drivers, r.label)
		}
	}
	if pr.Commits > 10 {
		score++
		drivers = append(drivers, fmt.Sprintf("%d commits", pr.Commits))
	}
	if pr.Base != "" && !defaultBranches[pr.Base] {
		score++
		drivers = append(drivers, fmt.Sprintf("stacked on %s", pr.Base))
	}
	if sp != nil && *sp > 0 {
		pts := 0
		switch {
		case *sp >= 8:
			pts = 2
		case *sp >= 5:
			pts = 1
		}
		if pts > 0 {
			score += pts
			drivers = append(drivers, fmt.Sprintf("%g story points", *sp))
		}
	}
	if depBumpRe.MatchString(pr.Title) {
		if score > 2 {
			score = 2
		}
		drivers = append(drivers, "dependency bump (capped)")
	}

	switch {
	case score <= 2:
		band = "L"
	case score <= 4:
		band = "M"
	case score <= 6:
		band = "H"
	default:
		band = "XL"
	}
	return band, score, drivers
}

// HoursBetween returns the rounded hours between two RFC3339 timestamps, or
// nil when either timestamp is empty or unparseable.
func HoursBetween(a, b string) *float64 {
	if a == "" || b == "" {
		return nil
	}
	ta, err := time.Parse(time.RFC3339Nano, a)
	if err != nil {
		return nil
	}
	tb, err := time.Parse(time.RFC3339Nano, b)
	if err != nil {
		return nil
	}
	h := math.Round(tb.Sub(ta).Hours()*10) / 10
	return &h
}

// Outcome classifies an authored PR's outcome relative to until.
func Outcome(reverted bool, merged, state, created string, followupCount int, until time.Time) string {
	if reverted {
		return "reverted"
	}
	if merged != "" {
		if followupCount > 0 {
			return "shipped-with-rework"
		}
		return "shipped"
	}
	if strings.EqualFold(state, "closed") {
		return "abandoned"
	}
	if len(created) >= len(dateLayout) {
		if cDate, err := ParseDate(created[:len(dateLayout)]); err == nil {
			ageDays := int(dateOnlyUTC(until).Sub(cDate).Hours() / 24)
			if ageDays >= 30 {
				return "stalled"
			}
		}
	}
	return "in-flight"
}

// ADFText flattens an Atlassian Document Format JSON value or plain string
// into compact plain text capped at limit runes.
func ADFText(raw json.RawMessage, limit int) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return truncateRunes(s, limit)
	}
	var node any
	if err := json.Unmarshal(raw, &node); err != nil {
		return ""
	}
	var parts []string
	var walk func(any)
	walk = func(n any) {
		switch v := n.(type) {
		case map[string]any:
			t, _ := v["type"].(string)
			if t == "text" {
				if txt, ok := v["text"].(string); ok {
					parts = append(parts, txt)
				}
			}
			if content, ok := v["content"].([]any); ok {
				for _, c := range content {
					walk(c)
				}
			}
			if t == "paragraph" || t == "heading" || t == "listItem" {
				parts = append(parts, " ")
			}
		case []any:
			for _, c := range v {
				walk(c)
			}
		}
	}
	walk(node)
	collapsed := strings.TrimSpace(wsRe.ReplaceAllString(strings.Join(parts, ""), " "))
	return truncateRunes(collapsed, limit)
}

func truncateRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit])
}

func excerptText(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + " …[truncated]"
}
