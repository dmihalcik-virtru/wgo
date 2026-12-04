package review

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// CacheDir returns the review cache root directory. WGO_REVIEW_CACHE (or legacy
// YIR_CACHE) overrides the default <wgoDir>/cache/review.
func CacheDir(wgoDir string) string {
	if v := strings.TrimSpace(os.Getenv("WGO_REVIEW_CACHE")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("YIR_CACHE")); v != "" {
		return v
	}
	return filepath.Join(wgoDir, "cache", "review")
}

// RunsDir is where `wgo review collect` writes run directories, relative to
// the wgo base directory (~/.wgo).
func RunsDir(wgoDir string) string {
	return filepath.Join(CacheDir(wgoDir), "runs")
}

// Resolve turns the user's argument into a run directory: an existing
// directory (relative to the working directory) is used as-is and wins over a
// run label of the same name, otherwise it names a run under RunsDir, and an
// empty argument picks the most recently modified run.
func Resolve(wgoDir, arg string) (string, error) {
	if arg != "" {
		if fi, err := os.Stat(arg); err == nil && fi.IsDir() {
			return arg, nil
		}
		dir := filepath.Join(RunsDir(wgoDir), arg)
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return dir, nil
		}
		return "", fmt.Errorf("no run %q: not a directory and not under %s; list runs with `wgo review runs`", arg, RunsDir(wgoDir))
	}

	entries, err := os.ReadDir(RunsDir(wgoDir))
	if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("read %s: %w", RunsDir(wgoDir), err)
	}
	if err != nil {
		return "", fmt.Errorf("no review runs found in %s: run `wgo review collect` first", RunsDir(wgoDir))
	}
	type run struct {
		name string
		mod  int64
	}
	var runs []run
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if fi, err := e.Info(); err == nil {
			runs = append(runs, run{e.Name(), fi.ModTime().UnixNano()})
		}
	}
	if len(runs) == 0 {
		return "", fmt.Errorf("no review runs found in %s: run `wgo review collect` first", RunsDir(wgoDir))
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].mod > runs[j].mod })
	return filepath.Join(RunsDir(wgoDir), runs[0].name), nil
}

// RunSummary describes one review run under RunsDir for `wgo review runs`.
type RunSummary struct {
	Label        string    `json:"label"`
	Dir          string    `json:"dir"`
	ModifiedAt   time.Time `json:"modified_at"`
	Me           string    `json:"me,omitempty"`
	Period       []string  `json:"period,omitempty"`
	PRsAuthored  int       `json:"prs_authored"`
	ReviewsGiven int       `json:"reviews_given"`
	JiraIssues   int       `json:"jira_issues"`
	Slices       int       `json:"slices"`
	Cards        int       `json:"cards"`
	ReportPath   string    `json:"report_path,omitempty"`
}

// ListRuns returns summaries of every review run under RunsDir(wgoDir), sorted
// newest-first. A missing runs directory returns an empty slice and nil error.
func ListRuns(wgoDir string) ([]RunSummary, error) {
	runsDir := RunsDir(wgoDir)
	entries, err := os.ReadDir(runsDir)
	if os.IsNotExist(err) {
		return []RunSummary{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", runsDir, err)
	}

	out := make([]RunSummary, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		dir := filepath.Join(runsDir, e.Name())
		s := RunSummary{
			Label:      e.Name(),
			Dir:        dir,
			ModifiedAt: fi.ModTime().UTC(),
		}
		var cov struct {
			Me     string         `json:"me"`
			Period []string       `json:"period"`
			Counts map[string]int `json:"counts"`
		}
		if readJSONFile(filepath.Join(dir, "coverage.json"), &cov) {
			s.Me = cov.Me
			s.Period = cov.Period
			s.PRsAuthored = cov.Counts["pr_authored"]
			s.ReviewsGiven = cov.Counts["pr_reviewed"]
			s.JiraIssues = cov.Counts["jira"]
		}
		var idx []jsonIndexLen
		if readJSONFile(filepath.Join(dir, "slices", "index.json"), &idx) {
			s.Slices = len(idx)
		}
		if cards, err := os.ReadDir(filepath.Join(dir, "cards")); err == nil {
			for _, c := range cards {
				if !c.IsDir() && strings.HasSuffix(c.Name(), ".json") {
					s.Cards++
				}
			}
		}
		rep := filepath.Join(wgoDir, "reviews", e.Name()+".md")
		if _, err := os.Stat(rep); err == nil {
			s.ReportPath = rep
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ModifiedAt.Equal(out[j].ModifiedAt) {
			return out[i].ModifiedAt.After(out[j].ModifiedAt)
		}
		return out[i].Label > out[j].Label
	})
	return out, nil
}

type jsonIndexLen struct {
	ID string `json:"id"`
}
