package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/jiracache"
)

func TestFetchPlanningOneBoardWideSearch(t *testing.T) {
	jiraHome(t, "[jira]\nsite = \"example.atlassian.net\"\n[jira.fields]\nsprint = \"customfield_10020\"\nstory_points = \"customfield_10016\"\n")
	oldFilter, oldSearch := planningBoardFilter, planningSearch
	t.Cleanup(func() { planningBoardFilter, planningSearch = oldFilter, oldSearch })
	planningBoardFilter = func(_ context.Context, board int) (int, error) {
		if board != 42 {
			t.Errorf("board = %d, want 42", board)
		}
		return 99, nil
	}
	issue := func(key, status, sprint, points string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"key":%q,"fields":{"summary":%q,"status":{"name":"Status","statusCategory":{"key":%q}},"issuetype":{"name":"Task"},"assignee":null,"customfield_10020":%s,"customfield_10016":%s}}`, key, key+" work", status, sprint, points))
	}
	raws := []json.RawMessage{
		issue("TEAM-201", "new", `[{"id":1241,"name":"Platform Sprint 5","state":"future"}]`, "3"),
		issue("TEAM-202", "paused", `[{"id":1241,"name":"Platform Sprint 5","state":"future"}]`, "null"),
		issue("TEAM-203", "indeterminate", `[{"id":1242,"name":"Web Sprint 6","state":"future"}]`, "5"),
		issue("TEAM-204", "new", "null", "2"),
		issue("TEAM-205", "new", `[{"id":1200,"name":"Past","state":"closed"}]`, "null"),
		issue("TEAM-206", "new", "null", "1"),
	}
	calls := 0
	planningSearch = func(_ context.Context, jql string, fields []string, limit int) ([]json.RawMessage, error) {
		calls++
		if !strings.HasPrefix(jql, "filter = 99 AND (") || !strings.Contains(jql, "sprint NOT IN (1240,1241,1242)") {
			t.Errorf("board query = %q", jql)
		}
		if limit != 6 || !slices.Contains(fields, "customfield_10020") || !slices.Contains(fields, "customfield_10016") {
			t.Errorf("fields %v, limit %d", fields, limit)
		}
		return raws, nil
	}
	req := jiracache.PlanningRequest{Board: 42, Limit: 5, Active: []int{1240}, Future: []int{1241, 1242}}
	got, err := (planningFetcher{}).FetchPlanningContext(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !got.Truncated || got.Returned != 5 || len(got.Tickets) != 5 || len(got.Sprints) != 2 {
		t.Fatalf("search calls %d; result %+v", calls, got)
	}
	if !slices.Equal(got.Sprints[0].Keys, []string{"TEAM-201", "TEAM-202"}) || !slices.Equal(got.Sprints[1].Keys, []string{"TEAM-203"}) || !slices.Equal(got.Candidates, []string{"TEAM-204", "TEAM-205"}) {
		t.Fatalf("memberships: sprints %+v, candidates %v", got.Sprints, got.Candidates)
	}
	if got.Tickets[1].Info.StoryPoints != nil || !got.Tickets[1].Info.StoryPointsKnown || got.Tickets[1].Info.StatusCategory != "" {
		t.Errorf("unestimated and unknown status lost: %+v", got.Tickets[1].Info)
	}
}

func TestPlanningRequiresKnownSprintField(t *testing.T) {
	jiraHome(t, "[jira]\nsite = \"example.atlassian.net\"\n")
	_, err := (planningFetcher{}).FetchPlanningContext(context.Background(), jiracache.PlanningRequest{Board: 42, Limit: 500, Future: []int{1241}})
	if err == nil || !strings.Contains(err.Error(), "[jira.fields] sprint") {
		t.Fatalf("missing field error = %v", err)
	}
}

func TestPlanningExcludesOtherBoardActiveAndFutureSprints(t *testing.T) {
	jiraHome(t, "[jira]\nsite = \"example.atlassian.net\"\n[jira.fields]\nsprint = \"customfield_10020\"\n")
	oldFilter, oldSearch := planningBoardFilter, planningSearch
	t.Cleanup(func() { planningBoardFilter, planningSearch = oldFilter, oldSearch })
	planningBoardFilter = func(context.Context, int) (int, error) { return 99, nil }
	planningSearch = func(context.Context, string, []string, int) ([]json.RawMessage, error) {
		issue := func(key, state string, id int) json.RawMessage {
			return json.RawMessage(fmt.Sprintf(`{"key":%q,"fields":{"summary":%q,"status":{"name":"To Do","statusCategory":{"key":"new"}},"customfield_10020":[{"id":%d,"state":%q}]}}`, key, key, id, state))
		}
		return []json.RawMessage{issue("TEAM-1", "active", 7000), issue("TEAM-2", "future", 7001), issue("TEAM-3", "closed", 6000)}, nil
	}
	got, err := (planningFetcher{}).FetchPlanningContext(context.Background(), jiracache.PlanningRequest{Board: 42, Limit: 500, Future: []int{1241}})
	if err != nil || !slices.Equal(got.Candidates, []string{"TEAM-3"}) {
		t.Fatalf("other-board sprint membership: candidates %v, error %v", got.Candidates, err)
	}
}
