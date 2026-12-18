package cmd

import (
	"context"
	"fmt"
	"slices"

	"github.com/dmihalcik-virtru/wgo/internal/jira"
	"github.com/dmihalcik-virtru/wgo/internal/jiracache"
)

// These seams keep the Jira adapter testable without a live site.
var (
	planningBoardFilter = jira.BoardFilterIDContext
	planningSearch      = jira.SearchIssuesJSONContext
	planningFetcherFn   = func() jiracache.PlanningFetcher { return planningFetcher{} }
)

type planningFetcher struct{}

func (planningFetcher) FetchPlanning(req jiracache.PlanningRequest) (jiracache.BoardPlanning, error) {
	return planningFetcher{}.FetchPlanningContext(context.Background(), req)
}

// FetchPlanningContext searches the exact saved-filter population of the
// configured board once. Returned tickets retain Jira's current facts; no
// result is silently treated as an empty future sprint or backlog.
func (planningFetcher) FetchPlanningContext(ctx context.Context, req jiracache.PlanningRequest) (jiracache.BoardPlanning, error) {
	ids := searchFactFieldIDs(ctx)
	if ids.Sprint == "" {
		return jiracache.BoardPlanning{}, fmt.Errorf("the Jira sprint field is unknown; set [jira.fields] sprint = \"customfield_<id>\" in ~/.wgo/config.toml or refresh a board ticket to discover it")
	}
	filterID, err := planningBoardFilter(ctx, req.Board)
	if err != nil {
		return jiracache.BoardPlanning{}, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = jiracache.DefaultPlanningLimit
	}
	raws, err := planningSearch(ctx, jira.PlanningJQL(filterID, req.Active, req.Future), jira.SearchFactFieldsFor(ids), limit+1)
	if err != nil {
		return jiracache.BoardPlanning{}, err
	}
	out := jiracache.BoardPlanning{Request: req, FilterID: filterID, Site: twgSiteHost(ctx), Tickets: []jiracache.SprintTicket{}, Candidates: []string{}}
	for _, id := range req.Future {
		out.Sprints = append(out.Sprints, jiracache.PlanningSprint{ID: id, Keys: []string{}})
	}
	if len(raws) > limit {
		out.Truncated = true
		raws = raws[:limit]
	}
	seen := map[string]bool{}
	for _, raw := range raws {
		facts, _, parseErr := jira.ParseFacts(raw, ids)
		if parseErr != nil || facts.Key == "" || facts.Sprints == nil {
			out.Skipped++
			continue
		}
		if seen[facts.Key] {
			continue
		}
		seen[facts.Key] = true
		out.Tickets = append(out.Tickets, jiracache.SprintTicket{Key: facts.Key, Info: infoFromFacts(facts)})
		future := false
		scheduledElsewhere := false
		for _, ref := range facts.Sprints {
			for i := range out.Sprints {
				if ref.ID == out.Sprints[i].ID {
					out.Sprints[i].Keys = append(out.Sprints[i].Keys, facts.Key)
					future = true
				}
			}
			scheduledElsewhere = scheduledElsewhere || slices.Contains(req.Active, ref.ID) || ref.State == "active" || ref.State == "future"
		}
		if !future && !scheduledElsewhere && facts.StatusCategory != "done" {
			out.Candidates = append(out.Candidates, facts.Key)
		}
	}
	out.Returned = len(out.Tickets)
	return out, nil
}
