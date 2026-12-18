package review

import (
	"fmt"
	"strings"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/contrib"
	"github.com/dmihalcik-virtru/wgo/internal/discovery"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/internal/links"
)

// LocalContextData mirrors local.json written alongside a review run.
type LocalContextData struct {
	Repos          []string `json:"repos,omitempty"`
	ContribWindow  string   `json:"contrib_window,omitempty"`
	ContribHeatmap string   `json:"contrib_heatmap,omitempty"`
}

// LocalAPI gathers local workspace URLs and a commit activity heatmap.
type LocalAPI interface {
	Collect(since, until, today time.Time) (LocalContextData, []string)
}

// DefaultLocalAPI reads discovered jj workspaces and local commit history
// in-process without shelling out to `wgo`.
type DefaultLocalAPI struct {
	Config *config.Config
}

func (l DefaultLocalAPI) Collect(since, until, today time.Time) (LocalContextData, []string) {
	var out LocalContextData
	var errs []string

	cfg := l.Config
	if cfg == nil {
		_ = config.Init()
		cfg = config.Get()
	}
	if cfg == nil {
		return out, []string{"local discovery: wgo config unavailable"}
	}

	d := discovery.FromConfig(cfg)
	repos, err := d.DiscoverAll()
	if err != nil {
		errs = append(errs, fmt.Sprintf("local discovery: %v", err))
		return out, errs
	}

	jjc := jj.NewCLI()
	seenURLs := map[string]bool{}
	repoPaths := make([]string, 0, len(repos))
	for _, r := range repos {
		repoPaths = append(repoPaths, r.Path)
		remotes, rerr := jjc.RemoteURLs(r.Path)
		if rerr != nil {
			continue
		}
		if u := links.RepoURL(remotes["origin"]); u != "" && !seenURLs[u] {
			seenURLs[u] = true
			out.Repos = append(out.Repos, u)
		}
	}

	weeks := int(dateOnlyUTC(today).Sub(dateOnlyUTC(since)).Hours()/(24*7)) + 1
	if weeks < 1 {
		weeks = 1
	}
	if weeks > 53 {
		weeks = 53
	}
	out.ContribWindow = fmt.Sprintf("last %d weeks to %s (period %s..%s)",
		weeks, dateOnlyUTC(today).Format(dateLayout), dateOnlyUTC(since).Format(dateLayout), dateOnlyUTC(until).Format(dateLayout))

	if len(repoPaths) > 0 {
		heatSince := today.AddDate(0, 0, -weeks*7)
		activities, total, cerr := contrib.Collect(repoPaths, heatSince, cfg.Author)
		if cerr != nil {
			errs = append(errs, fmt.Sprintf("local contrib: %v", cerr))
		} else {
			var b strings.Builder
			fmt.Fprintf(&b, "Git Activity — Last %d weeks\n\n", weeks)
			b.WriteString(contrib.RenderHeatmap(total, weeks, today))
			totalCommits := 0
			for _, n := range total {
				totalCommits += n
			}
			fmt.Fprintf(&b, "\nTotal: %d commits · %d repos\n", totalCommits, len(activities))
			out.ContribHeatmap = b.String()
		}
	}
	return out, errs
}
