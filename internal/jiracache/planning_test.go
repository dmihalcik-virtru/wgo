package jiracache

import (
	"errors"
	"testing"
)

type fakePlanningFetcher struct {
	data BoardPlanning
	err  error
}

func (f fakePlanningFetcher) FetchPlanning(PlanningRequest) (BoardPlanning, error) {
	return f.data, f.err
}

func TestPlanningCacheKeepsLastGoodSearchOnFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	req := PlanningRequest{Board: 42, Limit: 500, Active: []int{1234}, Future: []int{1235}}
	if r := ReadPlanning(req); r.State != Miss {
		t.Fatalf("cold cache = %+v", r)
	}
	data := BoardPlanning{FilterID: 99, Returned: 1, Tickets: []SprintTicket{{Key: "TEAM-1"}}, Sprints: []PlanningSprint{{ID: 1235, Keys: []string{"TEAM-1"}}}}
	if err := RefreshPlanningContext(t.Context(), fakePlanningFetcher{data: data}, req); err != nil {
		t.Fatal(err)
	}
	if r := ReadPlanning(req); r.State != Fresh || r.Data.Returned != 1 {
		t.Fatalf("fresh cache = %+v", r)
	}
	if err := RefreshPlanningContext(t.Context(), fakePlanningFetcher{err: errors.New("AUTH_REQUIRED")}, req); err == nil {
		t.Fatal("failed refresh returned nil")
	}
	if r := ReadPlanning(req); r.State != Stale || r.Failed || r.Data.Returned != 1 || r.Err != "AUTH_REQUIRED" {
		t.Fatalf("last good search lost: %+v", r)
	}
	changed := req
	changed.Future = []int{1236}
	if r := ReadPlanning(changed); r.State != Stale {
		t.Fatalf("different sprint window is not stale: %+v", r)
	}
}

func TestPlanningCacheColdFailureIsNotAnEmptyBoard(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	req := PlanningRequest{Board: 42, Limit: 500, Future: []int{1235}}
	if err := RefreshPlanningContext(t.Context(), fakePlanningFetcher{err: errors.New("not authenticated")}, req); err == nil {
		t.Fatal("failed refresh returned nil")
	}
	if r := ReadPlanning(req); !r.Failed || r.Err != "not authenticated" || r.Data.Returned != 0 {
		t.Fatalf("negative entry = %+v", r)
	}
}
