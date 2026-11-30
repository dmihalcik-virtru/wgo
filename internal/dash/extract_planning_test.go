package dash

import (
	"flag"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var updatePlanningGoldens = flag.Bool("update-planning", false, "rewrite the planning Markdown goldens")

const planningFixturePath = "testdata/planning_fixture.json"

func planningFixture(t *testing.T) *View {
	t.Helper()
	v, err := LoadFixture(planningFixturePath)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPlanningFixtureAndExtractGoldens(t *testing.T) {
	v := planningFixture(t)
	p := v.Snapshot.Planning
	if p == nil || len(p.Sprints) != 2 || len(p.Candidates) != 2 || p.Returned != 5 {
		t.Fatalf("planning fixture lacks two future sprints and two candidates: %+v", p)
	}
	for _, tc := range []struct{ query, golden string }{
		{"", "planning_extract.golden.md"},
		{"status_category:todo", "planning_extract_query.golden.md"},
	} {
		md, err := Extract(v, Fields(), nil, ExtractArgs{View: "planning", Board: "42", Query: tc.query})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join("testdata", tc.golden)
		if *updatePlanningGoldens {
			if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if md != string(want) {
			t.Errorf("%s differs from the planning extract:\n%s", tc.golden, md)
		}
		for _, text := range []string{"Board-wide scope", "No capacity forecast", "unestimated", "Unknown status", "unassigned", "Query matches"} {
			if !strings.Contains(md, text) {
				t.Errorf("%s lacks %q", tc.golden, text)
			}
		}
	}
}

func TestPlanningExtractPartialAndGaps(t *testing.T) {
	base := planningFixture(t)
	clone := func() *View {
		s := *base.Snapshot
		s.Sources = maps.Clone(s.Sources)
		s.Nodes = slices.Clone(s.Nodes)
		p := *s.Planning
		s.Planning = &p
		v, err := newView(&s, nil, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	t.Run("truncated", func(t *testing.T) {
		v := clone()
		v.Snapshot.Planning.Truncated = true
		md, err := Extract(v, Fields(), nil, ExtractArgs{View: "planning"})
		if err != nil || !strings.Contains(md, "truncated at the search limit; counts are partial") || !strings.Contains(md, "Sprint 1241: 2 tickets returned; partial board search") {
			t.Fatalf("truncated extract: %v\n%s", err, md)
		}
	})
	t.Run("missing board", func(t *testing.T) {
		v := clone()
		v.Snapshot.Planning = nil
		v.Snapshot.Sources[SourceJiraPlanning] = SourceStatus{State: Unknown, Detail: "no [jira] board is configured"}
		md, err := Extract(v, Fields(), nil, ExtractArgs{View: "planning"})
		if err != nil || !strings.Contains(md, "board is configured") || !strings.Contains(md, "Coverage: unknown") {
			t.Fatalf("missing board: %v\n%s", err, md)
		}
	})
	t.Run("no future sprints", func(t *testing.T) {
		v := clone()
		v.Snapshot.Planning = nil
		v.Snapshot.Nodes = slices.DeleteFunc(v.Snapshot.Nodes, func(n Node) bool { return n.Kind == KindSprint })
		v.Snapshot.Sources[SourceJiraPlanning] = SourceStatus{State: Unknown, Detail: "board 42 has no future sprints", Parts: []SourcePart{{Name: "board 42", State: Unknown}}}
		md, err := Extract(v, Fields(), nil, ExtractArgs{View: "planning"})
		if err != nil || !strings.Contains(md, "future sprints") || !strings.Contains(md, "Coverage: unknown") {
			t.Fatalf("no future sprint: %v\n%s", err, md)
		}
	})
	t.Run("failed search", func(t *testing.T) {
		v := clone()
		v.Snapshot.Planning = nil
		v.Snapshot.Sources[SourceJiraPlanning] = SourceStatus{State: Error, Detail: "board 42 planning failed", Parts: []SourcePart{{Name: "board 42", State: Error, Error: "AUTH_REQUIRED"}}}
		md, err := Extract(v, Fields(), nil, ExtractArgs{View: "planning"})
		if err != nil || !strings.Contains(md, "Planning search failed") || !strings.Contains(md, "AUTH_REQUIRED") || !strings.Contains(md, "Coverage: unknown") {
			t.Fatalf("failed search: %v\n%s", err, md)
		}
	})
	t.Run("paused with cached search", func(t *testing.T) {
		v := clone()
		v.Snapshot.Sources[SourceJiraPlanning] = SourceStatus{State: Error, Detail: "twg is not authenticated", Parts: []SourcePart{{Name: "board 42", State: Stale, Error: "AUTH_REQUIRED"}}}
		md, err := Extract(v, Fields(), nil, ExtractArgs{View: "planning"})
		if err != nil || !strings.Contains(md, "showing the last fetched search") || !strings.Contains(md, "TEAM-204") || !strings.Contains(md, "AUTH_REQUIRED") {
			t.Fatalf("paused cached search: %v\n%s", err, md)
		}
	})
	t.Run("wrong board", func(t *testing.T) {
		_, err := Extract(base, Fields(), nil, ExtractArgs{View: "planning", Board: "99"})
		if err == nil || !strings.Contains(err.Error(), "covers board 42") {
			t.Fatalf("wrong board error: %v", err)
		}
	})
}
