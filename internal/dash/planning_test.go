package dash

import (
	"slices"
	"testing"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/jiracache"
)

type planningSprintsStub struct{ data jiracache.BoardSprints }

func (f planningSprintsStub) FetchSprints(int, []string) (jiracache.BoardSprints, error) {
	return f.data, nil
}

type planningSearchStub struct{ data jiracache.BoardPlanning }

func (f planningSearchStub) FetchPlanning(jiracache.PlanningRequest) (jiracache.BoardPlanning, error) {
	return f.data, nil
}

func TestCollectorAddsPlanningTicketsToSharedGraphAndQuery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	future := []jiracache.SprintEntry{{ID: 1241, Name: "First", State: SprintFuture}, {ID: 1242, Name: "Second", State: SprintFuture}}
	if err := jiracache.RefreshSprints(planningSprintsStub{jiracache.BoardSprints{Sprints: future}}, 42, []string{JiraCurrentUser}); err != nil {
		t.Fatal(err)
	}
	req := jiracache.PlanningRequest{Board: 42, Limit: 500, Future: []int{1241, 1242}}
	points := 3.0
	data := jiracache.BoardPlanning{FilterID: 99, Returned: 2, Site: "example.atlassian.net",
		Tickets: []jiracache.SprintTicket{
			{Key: "TEAM-1", Info: jiracache.Info{Summary: "Future work", StatusCategory: StatusToDo, Sprints: []jiracache.SprintRef{{ID: 1241, Name: "First", State: SprintFuture}}, StoryPoints: &points, StoryPointsKnown: true}},
			{Key: "TEAM-2", Info: jiracache.Info{Summary: "Backlog work", StatusCategory: StatusToDo, Sprints: []jiracache.SprintRef{}, StoryPointsKnown: true}},
		},
		Sprints: []jiracache.PlanningSprint{{ID: 1241, Keys: []string{"TEAM-1"}}, {ID: 1242, Keys: []string{}}}, Candidates: []string{"TEAM-2"}}
	if err := jiracache.RefreshPlanningContext(t.Context(), planningSearchStub{data}, req); err != nil {
		t.Fatal(err)
	}
	c := NewCollector(Config{JiraBoard: 42, PlanningLimit: 500})
	b := &builder{nodes: map[string]*Node{}, edges: map[Edge]bool{}}
	effortNode := func(key string) string {
		id := effortNodeID(key)
		group := GroupSprint
		if key == GroupUngrouped {
			id, group = UngroupedID, GroupUngrouped
		}
		b.node(Node{ID: id, Kind: KindEffort, Label: key, Effort: &EffortInfo{Key: key, Group: group}})
		return id
	}
	var tally remoteTally
	var jobs []Job
	addJob := func(j Job) { jobs = append(jobs, j) }
	c.addSprints(b, effortNode, &tally, addJob)
	p, source := c.addPlanning(b, effortNode, &tally, addJob)
	if source.State != Fresh || p == nil || p.Returned != 2 || slices.ContainsFunc(jobs, func(j Job) bool { return j.Kind == JobPlanning || j.Kind == JobJira }) {
		t.Fatalf("planning status %+v, info %+v, jobs %+v", source, p, jobs)
	}
	for _, tc := range []struct{ key, state string }{{"TEAM-1", SprintFuture}, {"TEAM-2", "none"}} {
		n := b.nodes[jiraTicketID(tc.key)]
		if n == nil || n.Ticket == nil || n.Ticket.BoardScope != TicketScopeBoard || n.Ticket.PlanningState != tc.state || !n.Ticket.Freshness.hasData() {
			t.Errorf("%s: %+v", tc.key, n)
		}
	}
	if !b.edges[Edge{Source: jiraTicketID("TEAM-1"), Target: sprintNodeID(1241), Kind: EdgeInSprint}] ||
		!b.edges[Edge{Source: UngroupedID, Target: jiraTicketID("TEAM-2"), Kind: EdgeTracks}] {
		t.Errorf("future membership or backlog reachability missing: %v", b.edges)
	}
	s := &Snapshot{Schema: SchemaVersion, GeneratedAt: time.Now(), Sources: map[string]SourceStatus{SourceJiraPlanning: source}, Planning: p, Counts: Counts{Days: []string{}}}
	for _, n := range b.nodes {
		s.Nodes = append(s.Nodes, *n)
	}
	for e := range b.edges {
		s.Edges = append(s.Edges, e)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	v, err := newView(s, nil, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	q, err := v.Query("board_scope:board;sprint_state:none")
	if err != nil || !slices.Equal(q.Rows, []string{jiraTicketID("TEAM-2")}) {
		t.Fatalf("board-scope backlog query: %+v, %v", q, err)
	}
}
