package dash

import (
	"maps"
	"slices"
	"testing"
)

func init() {
	makePlanning := func(t testing.TB, change func(*Snapshot)) HandlerOptions {
		t.Helper()
		v, err := LoadFixture(planningFixturePath)
		if err != nil {
			t.Fatal(err)
		}
		if change != nil {
			s := *v.Snapshot
			s.Sources = maps.Clone(s.Sources)
			change(&s)
			v, err = newView(&s, nil, false, nil)
			if err != nil {
				t.Fatal(err)
			}
		}
		return HandlerOptions{Source: StaticSource{V: v}}
	}
	browserSuites = append(browserSuites,
		browserSuite{flag: "planning", options: func(t testing.TB) HandlerOptions { return makePlanning(t, nil) }},
		browserSuite{flag: "planning-truncated", options: func(t testing.TB) HandlerOptions {
			return makePlanning(t, func(s *Snapshot) {
				p := *s.Planning
				p.Truncated = true
				s.Planning = &p
			})
		}},
		browserSuite{flag: "planning-paused", options: func(t testing.TB) HandlerOptions {
			return makePlanning(t, func(s *Snapshot) {
				s.Sources[SourceJiraPlanning] = SourceStatus{State: Error, Detail: "twg is not authenticated", Parts: []SourcePart{{Name: "board 42", State: Stale, Error: "AUTH_REQUIRED"}}}
			})
		}},
		browserSuite{flag: "planning-noboard", options: func(t testing.TB) HandlerOptions {
			return makePlanning(t, func(s *Snapshot) {
				s.Planning = nil
				s.Sources[SourceJiraPlanning] = SourceStatus{State: Unknown, Detail: "no [jira] board is configured"}
			})
		}},
		browserSuite{flag: "planning-failed", options: func(t testing.TB) HandlerOptions {
			return makePlanning(t, func(s *Snapshot) {
				s.Planning = nil
				s.Sources[SourceJiraPlanning] = SourceStatus{State: Error, Detail: "planning search failed", Parts: []SourcePart{{Name: "board 42", State: Error, Error: "AUTH_REQUIRED"}}}
			})
		}},
		browserSuite{flag: "planning-nosprints", options: func(t testing.TB) HandlerOptions {
			return makePlanning(t, func(s *Snapshot) {
				s.Planning = nil
				s.Nodes = slices.DeleteFunc(s.Nodes, func(n Node) bool { return n.Kind == KindSprint })
				s.Edges = slices.DeleteFunc(s.Edges, func(e Edge) bool { return e.Kind == EdgeInSprint })
				s.Sources[SourceJiraPlanning] = SourceStatus{State: Unknown, Detail: "board 42 has no future sprints", Parts: []SourcePart{{Name: "board 42", State: Unknown}}}
			})
		}})
}
