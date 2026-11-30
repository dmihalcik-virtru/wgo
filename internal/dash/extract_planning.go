package dash

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// renderPlanning is shared by wgo dash --md and GET /api/extract. Every
// total covers the fetched board population even when a query narrows the
// matching tickets.
func renderPlanning(x *extractInput) (string, error) {
	s := x.v.Snapshot
	src := s.Sources[SourceJiraPlanning]
	board := 0
	if s.Planning != nil {
		board = s.Planning.Board
	} else {
		for _, part := range src.Parts {
			if n, err := strconv.Atoi(strings.TrimPrefix(part.Name, "board ")); err == nil {
				board = n
				break
			}
		}
	}
	if x.args.Board != "" && board > 0 && x.args.Board != strconv.Itoa(board) {
		return "", extractArgsError("board %s is not in this planning snapshot; it covers board %d", x.args.Board, board)
	}
	var b strings.Builder
	future := planningFutureSprints(s)
	if board == 0 || len(future) == 0 || s.Planning == nil {
		x.writePlanningGap(&b, board, future, src)
		return b.String(), nil
	}
	p := s.Planning
	loc := snapshotLocation(s.Timezone, s.GeneratedAt)
	fmt.Fprintf(&b, "## Sprint planning — board %d\n\n", board)
	fmt.Fprintf(&b, "Board-wide scope (saved filter %d) · %d returned of up to %d tickets", p.FilterID, p.Returned, p.Limit)
	if p.Truncated {
		b.WriteString(" · truncated at the search limit; counts are partial")
	}
	if p.Skipped > 0 {
		fmt.Fprintf(&b, " · %d unreadable search results omitted; counts are partial", p.Skipped)
	}
	fmt.Fprintf(&b, " · search fetched %s · %s.\n\n", planningTime(p.FetchedAt), src.State)
	if src.State == Error {
		fmt.Fprintf(&b, "Jira lookups are unavailable; showing the last fetched search. %s.\n\n", mdText(cmp.Or(src.Detail, "Check twg whoami")))
	}
	for _, part := range src.Parts {
		if part.Error != "" {
			fmt.Fprintf(&b, "Last search error: %s.\n\n", mdText(part.Error))
		}
	}
	b.WriteString("Points describe fetched tickets only. No capacity forecast is made.\n\n")
	byKey := map[string]*Node{}
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if n.Ticket != nil && n.Ticket.System == "jira" {
			byKey[n.Ticket.Key] = n
		}
	}
	bySprint := map[int][]string{}
	for _, sp := range p.Sprints {
		bySprint[sp.ID] = sp.Keys
	}
	for _, n := range future {
		sp := n.Sprint
		keys := bySprint[sp.ID]
		tickets, missing := planningNodes(keys, byKey)
		fmt.Fprintf(&b, "### %s\n\n", mdText(sprintName(sp)))
		b.WriteString("Board-wide scope · " + ticketsText(len(keys)) + " returned for this future sprint")
		if p.Truncated || p.Skipped > 0 {
			b.WriteString(" · partial board search")
		}
		if missing > 0 {
			fmt.Fprintf(&b, " · %d returned tickets missing from this snapshot", missing)
		}
		b.WriteString(".\n\n")
		if sp.Start.IsZero() || sp.End.IsZero() {
			b.WriteString("Dates unknown.\n\n")
		} else {
			fmt.Fprintf(&b, "%s to %s.\n\n", sp.Start.In(loc).Format("2006-01-02"), sp.End.In(loc).Format("2006-01-02"))
		}
		writePlanningGoal(&b, sp.Goal)
		writePlanningPoints(&b, tickets)
		writePlanningAssignees(&b, tickets)
		fmt.Fprintf(&b, "Query matches %d of %s in this sprint; totals above cover all returned tickets.\n\n", planningMatches(x, tickets), ticketsText(len(keys)))
	}
	candidates, missing := planningNodes(p.Candidates, byKey)
	b.WriteString("### Unscheduled candidates\n\n")
	fmt.Fprintf(&b, "Board-wide scope · %s returned, not done and in no active or future sprint", ticketsText(len(p.Candidates)))
	if p.Truncated || p.Skipped > 0 {
		b.WriteString(" · partial board search")
	}
	if missing > 0 {
		fmt.Fprintf(&b, " · %d returned tickets missing from this snapshot", missing)
	}
	b.WriteString(".\n\n")
	fmt.Fprintf(&b, "Query matches %d of %s.\n\n", planningMatches(x, candidates), ticketsText(len(p.Candidates)))
	if len(candidates) == 0 {
		b.WriteString("No candidates were returned in this search.\n\n")
	} else {
		for _, n := range candidates {
			t := n.Ticket
			assignee := cmp.Or(t.Assignee, "unassigned")
			parent := "none"
			if t.Parent != nil {
				parent = t.Parent.Key
			}
			match := ""
			if !x.res.Visible(n.ID) {
				match = " · outside query"
			}
			fmt.Fprintf(&b, "- %s — %s · %s · %s · %s · parent %s%s\n", x.nodeLink(n), mdText(t.Title), mdText(cmp.Or(t.Type, "type unknown")), planningPointsText(t), mdText(assignee), mdText(parent), match)
		}
		b.WriteString("\n")
	}
	x.writePlanningFooter(&b, board, p, future, bySprint)
	return b.String(), nil
}

func planningFutureSprints(s *Snapshot) []*Node {
	var out []*Node
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if n.Kind == KindSprint && n.Sprint != nil && n.Sprint.State == SprintFuture {
			out = append(out, n)
		}
	}
	slices.SortFunc(out, func(a, b *Node) int {
		return cmp.Or(a.Sprint.Start.Compare(b.Sprint.Start), cmp.Compare(a.Sprint.ID, b.Sprint.ID))
	})
	return out
}

func planningNodes(keys []string, byKey map[string]*Node) ([]*Node, int) {
	out := make([]*Node, 0, len(keys))
	missing := 0
	for _, key := range keys {
		if n := byKey[key]; n != nil {
			out = append(out, n)
		} else {
			missing++
		}
	}
	return out, missing
}

func planningMatches(x *extractInput, tickets []*Node) int {
	n := 0
	for _, t := range tickets {
		if x.res.Visible(t.ID) {
			n++
		}
	}
	return n
}

func writePlanningGoal(b *strings.Builder, goal string) {
	if goal == "" {
		b.WriteString("No sprint goal.\n\n")
		return
	}
	for _, line := range strings.Split(strings.ReplaceAll(goal, "\r\n", "\n"), "\n") {
		b.WriteString(strings.TrimRight("> "+mdText(line), " ") + "\n")
	}
	b.WriteString("\n")
}

func writePlanningPoints(b *strings.Builder, tickets []*Node) {
	p := countSprint(tickets)
	b.WriteString("Points by status of fetched tickets:\n\n")
	for _, part := range p.parts {
		fmt.Fprintf(b, "- %s: %s · %s\n", part.label, pointsText(part.points), ticketsText(part.tickets))
	}
	if len(p.unknownCategory) > 0 {
		var pts float64
		known := 0
		for _, n := range p.unknownCategory {
			if n.Ticket.StoryPointsKnown && n.Ticket.StoryPoints != nil {
				pts += *n.Ticket.StoryPoints
				known++
			}
		}
		if known > 0 {
			fmt.Fprintf(b, "- Unknown status: %s · %s (outside the bar denominator)\n", pointsText(pts), ticketsText(len(p.unknownCategory)))
		} else {
			fmt.Fprintf(b, "- Unknown status: %s, no estimated points (outside the bar denominator)\n", ticketsText(len(p.unknownCategory)))
		}
	}
	b.WriteString("\n")
	if len(p.unestimated) > 0 {
		fmt.Fprintf(b, "%d unestimated %s.\n\n", len(p.unestimated), plural(len(p.unestimated), "ticket", "tickets"))
	}
	if len(p.unknownPoints) > 0 {
		fmt.Fprintf(b, "%s with points unknown.\n\n", ticketsText(len(p.unknownPoints)))
	}
}

type planningAssignee struct {
	name                               string
	count, known, unestimated, unknown int
	points                             float64
}

func writePlanningAssignees(b *strings.Builder, tickets []*Node) {
	groups := map[string]*planningAssignee{}
	for _, n := range tickets {
		t := n.Ticket
		name := cmp.Or(t.Assignee, "unassigned")
		if groups[name] == nil {
			groups[name] = &planningAssignee{name: name}
		}
		g := groups[name]
		g.count++
		switch {
		case !t.StoryPointsKnown:
			g.unknown++
		case t.StoryPoints == nil:
			g.unestimated++
		default:
			g.known++
			g.points += *t.StoryPoints
		}
	}
	b.WriteString("Assignees of fetched tickets:\n\n")
	names := mapsKeys(groups)
	slices.Sort(names)
	for _, name := range names {
		g := groups[name]
		measure := "no estimated points"
		if g.known > 0 {
			measure = pointsText(g.points)
		}
		fmt.Fprintf(b, "- %s: %s · %s", mdText(name), ticketsText(g.count), measure)
		if g.unestimated > 0 {
			fmt.Fprintf(b, " · %d unestimated", g.unestimated)
		}
		if g.unknown > 0 {
			fmt.Fprintf(b, " · %d with points unknown", g.unknown)
		}
		b.WriteString("\n")
	}
	if len(groups) == 0 {
		b.WriteString("- No tickets returned.\n")
	}
	b.WriteString("\n")
}

func mapsKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func planningPointsText(t *TicketInfo) string {
	if !t.StoryPointsKnown {
		return "points unknown"
	}
	if t.StoryPoints == nil {
		return "unestimated"
	}
	return pointsText(*t.StoryPoints)
}

func planningTime(t time.Time) string {
	if t.IsZero() {
		return "unknown time"
	}
	return t.Format("2006-01-02 15:04 -07:00")
}

func (x *extractInput) writePlanningGap(b *strings.Builder, board int, future []*Node, src SourceStatus) {
	title := "Planning data unavailable"
	switch {
	case board == 0:
		title = "No [jira] board is configured"
	case len(future) == 0 && (src.State == Fresh || strings.Contains(src.Detail, "no future sprints")):
		title = "No future sprints on board " + strconv.Itoa(board)
	case len(future) == 0:
		title = "Future sprints are unavailable for board " + strconv.Itoa(board)
	case src.State == Error:
		title = "Planning search failed for board " + strconv.Itoa(board)
	}
	b.WriteString("## Sprint planning unavailable: " + mdText(title) + "\n\n")
	if src.Detail != "" {
		b.WriteString(mdText(src.Detail) + ".\n\n")
	}
	for _, part := range src.Parts {
		if part.Error != "" {
			b.WriteString("Last search error: " + mdText(part.Error) + ".\n\n")
		}
	}
	if board == 0 {
		b.WriteString("Set the board in ~/.wgo/config.toml:\n\n```toml\n[jira]\nboard = <id>\n```\n\n")
	} else if len(future) == 0 {
		b.WriteString("Create a future sprint on the configured Jira board, or refresh its sprint list.\n\n")
	} else {
		b.WriteString("Run `wgo dash --json --refresh` and check `twg whoami` if Jira cannot be read.\n\n")
	}
	b.WriteString("Board-wide coverage is unknown; no ticket count is inferred. No capacity forecast is made.\n\n")
	x.writePlanningFooter(b, board, nil, future, nil)
}

func (x *extractInput) writePlanningFooter(b *strings.Builder, board int, p *PlanningInfo, future []*Node, bySprint map[int][]string) {
	s := x.v.Snapshot
	b.WriteString("---\n\n")
	fmt.Fprintf(b, "Snapshot %s · generation %d · board-wide planning scope", s.GeneratedAt.Format("2006-01-02 15:04 -07:00"), s.Generation)
	if board > 0 {
		fmt.Fprintf(b, " · board %d", board)
	}
	b.WriteString("\n\n")
	if p == nil {
		b.WriteString("Coverage: unknown.\n\n")
	} else {
		fmt.Fprintf(b, "Coverage: saved filter %d · %d returned of up to %d · fetched %s", p.FilterID, p.Returned, p.Limit, planningTime(p.FetchedAt))
		if p.Truncated {
			b.WriteString(" · truncated")
		}
		if p.Skipped > 0 {
			fmt.Fprintf(b, " · %d unreadable results", p.Skipped)
		}
		b.WriteString(".\n\n")
		for _, n := range future {
			fmt.Fprintf(b, "- Sprint %d: %s returned", n.Sprint.ID, ticketsText(len(bySprint[n.Sprint.ID])))
			if p.Truncated || p.Skipped > 0 {
				b.WriteString("; partial board search")
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if x.args.Query == "" {
		b.WriteString("Query: none (all returned planning tickets)\n\n")
	} else {
		b.WriteString("Query: " + mdCode(x.args.Query) + "\n\n")
	}
	x.writeSources(b)
}
