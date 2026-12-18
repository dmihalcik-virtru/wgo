package dash

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/jiracache"
)

// addPlanning reads the one board-wide search cache and queues a refresh when
// needed. The search's exact membership lives in Snapshot.Planning; ticket
// nodes carry the facts and selection shared with all other views.
func (c *Collector) addPlanning(b *builder, effortNode func(string) string, jira *remoteTally, addJob func(Job)) (*PlanningInfo, SourceStatus) {
	board := c.cfg.JiraBoard
	if board <= 0 {
		return nil, SourceStatus{State: Unknown, Detail: "no [jira] board is configured; set [jira] board = <id> in ~/.wgo/config.toml for planning"}
	}
	sr := jiracache.ReadSprints(board, jiracache.SprintTTL)
	if sr.State == jiracache.Miss {
		return nil, SourceStatus{State: Unknown, Detail: "board " + strconv.Itoa(board) + "'s sprint list is not known yet; refresh Jira sprints first"}
	}
	if sr.Failed {
		return nil, SourceStatus{State: Error, Detail: "board " + strconv.Itoa(board) + "'s sprint list failed; check twg is installed and authenticated (twg whoami)", Parts: []SourcePart{{Name: "board " + strconv.Itoa(board), State: Error, Error: sr.Err}}}
	}
	req := jiracache.PlanningRequest{Board: board, Limit: c.cfg.PlanningLimit}
	for _, sp := range sr.Data.Sprints {
		switch sp.State {
		case SprintActive:
			req.Active = append(req.Active, sp.ID)
		case SprintFuture:
			req.Future = append(req.Future, sp.ID)
		}
	}
	slices.Sort(req.Active)
	slices.Sort(req.Future)
	if len(req.Future) == 0 {
		return nil, SourceStatus{State: Unknown, Detail: "board " + strconv.Itoa(board) + " has no future sprints; create a future sprint on the board to plan it"}
	}
	r := jiracache.ReadPlanning(req)
	state := Fresh
	detail := ""
	switch {
	case r.State == jiracache.Miss:
		state = Unknown
		detail = "board " + strconv.Itoa(board) + "'s planning search is not cached yet; wgo dash fetches it in the background (or run wgo dash --json --refresh)"
	case r.Failed:
		state = Error
		detail = "board " + strconv.Itoa(board) + "'s planning search failed; check twg is installed and authenticated (twg whoami)"
	case r.State == jiracache.Stale || sr.State == jiracache.Stale:
		state = Stale
	}
	if (r.State == jiracache.Stale || r.State == jiracache.Miss) && r.Retry {
		addJob(Job{Kind: JobPlanning, Planning: req})
	}
	part := SourcePart{Name: "board " + strconv.Itoa(board), State: state, FetchedAt: r.FetchedAt, Truncated: r.Data.Truncated, Incomplete: r.Data.Skipped > 0, Error: r.Err}
	if state == Error {
		part.FetchedAt = time.Time{}
	}
	source := SourceStatus{State: state, Detail: detail, Parts: []SourcePart{part}}
	switch state {
	case Fresh:
		source.Fresh = 1
	case Stale:
		source.Stale = 1
	case Unknown:
		source.Unknown = 1
	case Error:
		source.Error = 1
	}
	if state == Error || state == Unknown {
		return nil, source
	}
	data := r.Data
	if !samePlanningWindow(data.Request, req) {
		// The saved result is for a different sprint list or limit. Its old
		// membership cannot be passed off as this board's current planning.
		source.State, source.Detail, source.Fresh, source.Stale, source.Unknown = Unknown, "board "+strconv.Itoa(board)+"'s planning search covers an earlier sprint list or limit; refresh it", 0, 0, 1
		return nil, source
	}
	info := &PlanningInfo{Board: board, FilterID: data.FilterID, Limit: req.Limit, Returned: data.Returned, Truncated: data.Truncated, Skipped: data.Skipped, FetchedAt: r.FetchedAt, Candidates: slices.Clone(data.Candidates)}
	for _, sp := range data.Sprints {
		info.Sprints = append(info.Sprints, PlanningSprintInfo{ID: sp.ID, Keys: slices.Clone(sp.Keys)})
	}
	if data.Truncated || data.Skipped > 0 {
		source.Detail = "board-wide search returned " + strconv.Itoa(data.Returned) + " of up to " + strconv.Itoa(req.Limit) + " tickets"
		if data.Truncated {
			source.Detail += "; truncated at the limit"
		}
		if data.Skipped > 0 {
			source.Detail += "; " + strconv.Itoa(data.Skipped) + " unreadable results omitted"
		}
	}
	selected := map[string]string{}
	for _, sp := range data.Sprints {
		for _, key := range sp.Keys {
			selected[key] = SprintFuture
		}
	}
	for _, key := range data.Candidates {
		if selected[key] == "" {
			selected[key] = "none"
		}
	}
	for _, t := range data.Tickets {
		kind := selected[t.Key]
		if kind == "" {
			continue
		}
		id := jiraTicketID(t.Key)
		if b.nodes[id] == nil {
			// The board search already returned the facts needed by the dash.
			// Creating a planning-only ticket through jiraTicketNode would
			// queue another lookup for every ticket in a 500-item result.
			b.node(Node{ID: id, Kind: KindTicket, Label: t.Key, Ticket: &TicketInfo{Key: t.Key, System: "jira"}})
			jira.add(state, r.FetchedAt)
		}
		ti := b.nodes[id].Ticket
		if !ti.Freshness.hasData() || ti.FetchedAt.Before(r.FetchedAt) {
			applyJiraFacts(ti, t.Info)
			ti.Freshness, ti.FetchedAt, ti.Error = state, r.FetchedAt, ""
		}
		if ti.URL == "" && data.Site != "" {
			ti.URL = "https://" + strings.TrimPrefix(strings.TrimPrefix(data.Site, "https://"), "http://") + "/browse/" + t.Key
		}
		ti.BoardScope, ti.PlanningState = TicketScopeBoard, kind
	}
	for _, sp := range data.Sprints {
		for _, key := range sp.Keys {
			id := jiraTicketID(key)
			if n := b.nodes[id]; n != nil && n.Ticket != nil {
				if !slices.ContainsFunc(n.Ticket.Sprints, func(ref SprintRef) bool { return ref.ID == sp.ID }) {
					n.Ticket.Sprints = append(n.Ticket.Sprints, SprintRef{ID: sp.ID, State: SprintFuture})
				}
				b.edge(id, sprintNodeID(sp.ID), EdgeInSprint)
			}
		}
	}
	// Every ticket remains reachable in the shared graph and selection.
	// Planning-only future tickets join their sprint group; backlog tickets
	// join Ungrouped, without altering an existing local-work attribution.
	led := map[string]bool{}
	for e := range b.edges {
		if e.Kind == EdgeTicket || e.Kind == EdgeTracks {
			led[e.Target] = true
		}
	}
	for key, kind := range selected {
		id := jiraTicketID(key)
		if b.nodes[id] == nil || led[id] {
			continue
		}
		effort := effortNode(GroupUngrouped)
		if kind == SprintFuture {
			for _, sp := range data.Sprints {
				if slices.Contains(sp.Keys, key) {
					effort = effortNode(sprintEffortKey(sp.ID))
					if en, sn := b.nodes[effort], b.nodes[sprintNodeID(sp.ID)]; en != nil && sn != nil {
						en.Label, en.Effort.Description = sn.Label, sn.Sprint.Goal
					}
					break
				}
			}
		}
		b.edge(effort, id, EdgeTracks)
	}
	return info, source
}

func samePlanningWindow(a, b jiracache.PlanningRequest) bool {
	return a.Board == b.Board && a.Limit == b.Limit && slices.Equal(a.Active, b.Active) && slices.Equal(a.Future, b.Future)
}
