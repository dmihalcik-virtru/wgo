package jira

import (
	"context"
	"encoding/json"
	"testing"
)

func TestPlanningJQLUsesBoardFilterAndExcludesActiveSprints(t *testing.T) {
	got := PlanningJQL(99, []int{1240}, []int{1242, 1241})
	want := "filter = 99 AND (sprint in (1241,1242) OR (statusCategory != Done AND ((sprint NOT IN (1240,1241,1242) AND sprint NOT IN openSprints() AND sprint NOT IN futureSprints()) OR sprint is EMPTY))) ORDER BY updated DESC"
	if got != want {
		t.Fatalf("planning JQL = %q, want %q", got, want)
	}
}

func TestBoardFilterIDRecognizesTWGBoardShapes(t *testing.T) {
	for _, raw := range []string{
		`{"id":42,"filterId":99}`,
		`{"id":42,"filter":{"id":"99"}}`,
		`{"boards":[{"id":"42","filter":{"id":"99"}}]}`,
		`{"items":[{"input":"42","data":{"board":{"id":42,"filterId":"99"}}}]}`,
	} {
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatal(err)
		}
		if got := boardFilterID(v); got != 99 {
			t.Errorf("%s: filter ID = %d, want 99", raw, got)
		}
	}
}

func TestBoardFilterIDUsesBoardScopeQuery(t *testing.T) {
	withFakeTwg(t, `case " $* " in *" jira board scope query --id 42 "*) ;; *) exit 2;; esac
echo '{"apiVersion":"v2","data":{"id":42,"filter":{"id":"99"}}}'`)
	got, err := BoardFilterIDContext(context.Background(), 42)
	if err != nil || got != 99 {
		t.Fatalf("board filter ID = %d, %v; want 99", got, err)
	}
}
