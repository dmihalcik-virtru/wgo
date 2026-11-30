package jira

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var teamFieldIDRe = regexp.MustCompile(`^customfield_[0-9]+$`)
var teamIssueKeyRe = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)

// TeamOption retains Jira's option ID as well as the label accepted by twg.
type TeamOption struct {
	ID    string
	Label string
}

type TeamValue struct {
	State  string // missing, blank, option, or unreadable
	Option TeamOption
}

func (v TeamValue) String() string {
	switch v.State {
	case "blank":
		return "(blank)"
	case "missing":
		return "(field absent)"
	case "unreadable":
		return "(unreadable)"
	case "option":
		if v.Option.Label != "" {
			return v.Option.Label
		}
	}
	return "(unknown)"
}

type TeamIssue struct {
	Key    string
	Parent string
	Type   string
	Team   TeamValue
}

// ParseTeamIssue distinguishes a missing field from Jira's explicit null.
// twg may return either flattened work items or the REST fields object.
func ParseTeamIssue(raw []byte, fieldID string) (TeamIssue, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return TeamIssue{}, fmt.Errorf("parse work item: %w", err)
	}
	var issue TeamIssue
	if err := json.Unmarshal(doc["key"], &issue.Key); err != nil || !teamIssueKeyRe.MatchString(issue.Key) {
		return TeamIssue{}, fmt.Errorf("work item has no valid key")
	}
	fields := doc
	if nested, ok := doc["fields"]; ok {
		if err := json.Unmarshal(nested, &fields); err != nil || fields == nil {
			return TeamIssue{}, fmt.Errorf("%s has unreadable fields", issue.Key)
		}
	}
	if rawParent, ok := fields["parent"]; ok && !bytes.Equal(bytes.TrimSpace(rawParent), []byte("null")) {
		var parent struct {
			Key string `json:"key"`
		}
		if json.Unmarshal(rawParent, &parent) == nil {
			issue.Parent = parent.Key
		}
	}
	for _, key := range []string{"issuetype", "issueType"} {
		var typ struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(fields[key], &typ) == nil && typ.Name != "" {
			issue.Type = typ.Name
			break
		}
	}
	value, ok := fields[fieldID]
	if !ok {
		issue.Team.State = "missing"
		return issue, nil
	}
	if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		issue.Team.State = "blank"
		return issue, nil
	}
	if option, ok := parseTeamOption(value); ok {
		issue.Team = TeamValue{State: "option", Option: option}
	} else {
		issue.Team.State = "unreadable"
	}
	return issue, nil
}

func parseTeamOption(raw json.RawMessage) (TeamOption, bool) {
	var obj struct {
		ID    json.RawMessage `json:"id"`
		Value string          `json:"value"`
		Name  string          `json:"name"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return TeamOption{}, false
	}
	option := TeamOption{Label: strings.TrimSpace(obj.Value)}
	if option.Label == "" {
		option.Label = strings.TrimSpace(obj.Name)
	}
	if len(obj.ID) > 0 {
		if json.Unmarshal(obj.ID, &option.ID) != nil {
			var number json.Number
			if json.Unmarshal(obj.ID, &number) != nil {
				return TeamOption{}, false
			}
			option.ID = number.String()
		}
	}
	return option, option.Label != ""
}

// DiscoverTeamAssignmentFieldID requires one exact custom field name. A
// similarly named "Team" field is not safe for this write command.
func DiscoverTeamAssignmentFieldID(raw []byte) (string, error) {
	fields, err := metadataFields(raw)
	if err != nil {
		return "", err
	}
	var matches []string
	for _, field := range fields {
		if strings.TrimSpace(field.Name) == "Team Assignment" && teamFieldIDRe.MatchString(field.ID) {
			matches = append(matches, field.ID)
		}
	}
	slices.Sort(matches)
	matches = slices.Compact(matches)
	if len(matches) != 1 {
		return "", fmt.Errorf("expected one exact Team Assignment custom field, found %d; set [jira.fields] team = \"customfield_<id>\" in ~/.wgo/config.toml", len(matches))
	}
	return matches[0], nil
}

type teamMetadataField struct {
	ID            string            `json:"id"`
	Key           string            `json:"key"`
	Name          string            `json:"name"`
	AllowedValues []json.RawMessage `json:"allowedValues"`
	Operations    []string          `json:"operations"`
}

func metadataFields(raw []byte) ([]teamMetadataField, error) {
	var doc struct {
		Fields json.RawMessage `json:"fields"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse update metadata: %w", err)
	}
	var fields []teamMetadataField
	if len(doc.Fields) == 0 {
		return nil, fmt.Errorf("update metadata has no fields")
	}
	fieldData := bytes.TrimSpace(doc.Fields)
	if len(fieldData) == 0 {
		return nil, fmt.Errorf("update metadata has no fields")
	}
	if fieldData[0] == '[' {
		if err := json.Unmarshal(fieldData, &fields); err != nil {
			return nil, fmt.Errorf("parse update metadata fields: %w", err)
		}
	} else {
		var named map[string]teamMetadataField
		if err := json.Unmarshal(fieldData, &named); err != nil {
			return nil, fmt.Errorf("parse update metadata fields: %w", err)
		}
		for id, field := range named {
			if field.ID == "" {
				field.ID = id
			}
			fields = append(fields, field)
		}
	}
	for i := range fields {
		if !teamFieldIDRe.MatchString(fields[i].ID) {
			fields[i].ID = fields[i].Key
		}
	}
	return fields, nil
}

// AllowedTeamOption checks both editability and the canonical option ID.
func AllowedTeamOption(raw []byte, fieldID string, source TeamOption) (TeamOption, string, error) {
	fields, err := metadataFields(raw)
	if err != nil {
		return TeamOption{}, "", err
	}
	if source.ID == "" || source.Label == "" {
		return TeamOption{}, "selected parent has no usable Team Assignment option ID and label", nil
	}
	for _, field := range fields {
		if field.ID != fieldID {
			continue
		}
		if len(field.Operations) > 0 && !slices.Contains(field.Operations, "set") {
			return TeamOption{}, "Team Assignment cannot be set on this work item; check Jira edit permission and field configuration", nil
		}
		if len(field.AllowedValues) == 0 {
			return TeamOption{}, "Team Assignment has no readable allowed options for this work item", nil
		}
		for _, value := range field.AllowedValues {
			option, ok := parseTeamOption(value)
			if ok && option.ID == source.ID && option.Label != "" {
				return option, "", nil
			}
		}
		return TeamOption{}, fmt.Sprintf("Team Assignment option %q (ID %s) is unavailable for this work item", source.Label, source.ID), nil
	}
	return TeamOption{}, "Team Assignment is not editable or is outside this work item's field context; check Jira edit permission and field configuration", nil
}

// TeamSyncClient keeps Jira I/O behind one seam for the planner and tests.
type TeamSyncClient interface {
	Get(context.Context, string, string) (TeamIssue, error)
	Search(context.Context, string, string) ([]TeamIssue, error)
	Metadata(context.Context, string) ([]byte, error)
	Update(context.Context, string, string, string) error
}

type twgTeamSyncClient struct{}

func NewTeamSyncClient() TeamSyncClient { return twgTeamSyncClient{} }

func (twgTeamSyncClient) Get(ctx context.Context, key, fieldID string) (TeamIssue, error) {
	raw, err := GetIssueJSONContext(ctx, key, "key,parent,issuetype,"+fieldID)
	if err != nil {
		return TeamIssue{}, err
	}
	return ParseTeamIssue(raw, fieldID)
}

func (twgTeamSyncClient) Search(ctx context.Context, jql, fieldID string) ([]TeamIssue, error) {
	raws, err := SearchIssuesJSONContext(ctx, jql, []string{"key", "parent", "issuetype", fieldID}, int(^uint(0)>>1))
	if err != nil {
		return nil, err
	}
	issues := make([]TeamIssue, 0, len(raws))
	for _, raw := range raws {
		issue, err := ParseTeamIssue(raw, fieldID)
		if err != nil {
			return nil, err
		}
		issues = append(issues, issue)
	}
	return issues, nil
}

func (twgTeamSyncClient) Metadata(ctx context.Context, key string) ([]byte, error) {
	return runContext(ctx, "jira", "workitem", "field", "update-metadata", "--id", key)
}

func (twgTeamSyncClient) Update(ctx context.Context, key, fieldID, label string) error {
	if !teamIssueKeyRe.MatchString(key) || !teamFieldIDRe.MatchString(fieldID) || strings.TrimSpace(label) == "" {
		return fmt.Errorf("invalid Team Assignment update for %q", key)
	}
	// twg parses --field values as JSON when possible. Always encode the
	// label as a JSON string so a numeric or boolean-looking option stays a
	// label, and never becomes a different Jira field value type.
	quoted, err := json.Marshal(label)
	if err != nil {
		return err
	}
	_, err = runContext(ctx, "jira", "workitem", "update", "--id", key, "--field", fieldID+"="+string(quoted))
	return err
}

// TeamSyncRow is one descendant decision. Action is would set, changed,
// unchanged, skipped, or failed; Reason explains skips and failures.
type TeamSyncRow struct {
	Key      string
	Parent   string
	Current  TeamValue
	Proposed TeamOption
	Action   string
	Reason   string
	root     string
	write    string
}

type TeamSyncPlan struct {
	Rows  []TeamSyncRow
	Roots map[string]TeamOption
}

type TeamSyncCounts struct {
	WouldSet  int
	Changed   int
	Unchanged int
	Skipped   int
	Failed    int
}

func (p TeamSyncPlan) Counts() TeamSyncCounts {
	var counts TeamSyncCounts
	for _, row := range p.Rows {
		switch row.Action {
		case "would set":
			counts.WouldSet++
		case "changed":
			counts.Changed++
		case "unchanged":
			counts.Unchanged++
		case "skipped":
			counts.Skipped++
		case "failed":
			counts.Failed++
		}
	}
	return counts
}

type TeamSyncScope struct {
	Parent  string
	Team    string
	FieldID string
}

// PlanTeamSync reads the selected trees and edit metadata before any write.
// Search errors are isolated to individual parents so other branches remain
// available. Roots are sources and are listed only if unusable.
func PlanTeamSync(ctx context.Context, client TeamSyncClient, scope TeamSyncScope) (TeamSyncPlan, error) {
	if !teamFieldIDRe.MatchString(scope.FieldID) {
		return TeamSyncPlan{}, fmt.Errorf("invalid Team Assignment field ID %q", scope.FieldID)
	}
	var roots []TeamIssue
	if scope.Parent != "" {
		if !teamIssueKeyRe.MatchString(scope.Parent) {
			return TeamSyncPlan{}, fmt.Errorf("invalid parent work item key %q", scope.Parent)
		}
		root, err := client.Get(ctx, scope.Parent, scope.FieldID)
		if err != nil {
			return TeamSyncPlan{}, fmt.Errorf("read parent %s: %w", scope.Parent, err)
		}
		roots = []TeamIssue{root}
	} else {
		jql := fmt.Sprintf("issuetype = Epic AND %s = %s ORDER BY key ASC", teamJQLField(scope.FieldID), quoteJQL(scope.Team))
		var err error
		roots, err = client.Search(ctx, jql, scope.FieldID)
		if err != nil {
			return TeamSyncPlan{}, fmt.Errorf("find epics for team %q: %w", scope.Team, err)
		}
	}
	slices.SortFunc(roots, func(a, b TeamIssue) int { return strings.Compare(a.Key, b.Key) })
	plan := TeamSyncPlan{Roots: map[string]TeamOption{}}
	seen := map[string]bool{}
	rowIndex := map[string]int{}
	frontier := make([]string, 0, len(roots))
	rootFor := map[string]string{}
	for _, root := range roots {
		if seen[root.Key] {
			continue
		}
		seen[root.Key] = true
		if scope.Team != "" && (root.Type != "" && !strings.EqualFold(root.Type, "Epic") || !strings.EqualFold(root.Team.Option.Label, scope.Team)) {
			plan.Rows = append(plan.Rows, TeamSyncRow{Key: root.Key, Current: root.Team, Action: "skipped", Reason: "epic no longer matches the selected team"})
			continue
		}
		if root.Team.State != "option" || root.Team.Option.ID == "" || root.Team.Option.Label == "" {
			plan.Rows = append(plan.Rows, TeamSyncRow{Key: root.Key, Current: root.Team, Action: "skipped", Reason: "selected parent has no usable Team Assignment option ID and label"})
			continue
		}
		plan.Roots[root.Key] = root.Team.Option
		rootFor[root.Key] = root.Key
		frontier = append(frontier, root.Key)
	}
	for len(frontier) > 0 {
		children, failures, orphans := queryTeamChildren(ctx, client, frontier, scope.FieldID)
		for _, key := range frontier {
			if err := failures[key]; err != nil {
				if index, ok := rowIndex[key]; ok {
					plan.Rows[index].Action = "failed"
					plan.Rows[index].Reason = "query children: " + err.Error()
				} else {
					plan.Rows = append(plan.Rows, TeamSyncRow{Key: key, Action: "failed", Reason: "query children: " + err.Error(), root: rootFor[key]})
					rowIndex[key] = len(plan.Rows) - 1
				}
			}
		}
		for _, issue := range orphans {
			if seen[issue.Key] {
				continue
			}
			seen[issue.Key] = true
			plan.Rows = append(plan.Rows, TeamSyncRow{Key: issue.Key, Parent: issue.Parent, Current: issue.Team, Action: "failed", Reason: "child query returned a work item without a selected, readable immediate parent"})
			rowIndex[issue.Key] = len(plan.Rows) - 1
		}
		next := []string{}
		for _, key := range frontier {
			group := children[key]
			slices.SortFunc(group, func(a, b TeamIssue) int { return strings.Compare(a.Key, b.Key) })
			for _, child := range group {
				if seen[child.Key] {
					continue
				}
				seen[child.Key] = true
				root := rootFor[key]
				source := plan.Roots[root]
				row := TeamSyncRow{Key: child.Key, Parent: key, Current: child.Team, Proposed: source, root: root}
				switch {
				case child.Team.State == "missing":
					row.Action, row.Reason = "skipped", "Team Assignment field is absent or outside the work item's context; subtree skipped"
				case child.Team.State == "unreadable" || child.Team.State == "option" && child.Team.Option.ID == "":
					row.Action, row.Reason = "skipped", "Team Assignment value cannot be read as an option ID; subtree skipped"
				case child.Team.State == "option" && child.Team.Option.ID != source.ID:
					row.Action, row.Reason = "skipped", "explicit Team Assignment retained; subtree skipped"
				case child.Team.State == "option":
					row.Action = "unchanged"
					next = append(next, child.Key)
					rootFor[child.Key] = root
				case child.Team.State == "blank":
					row.Action = "would set"
					next = append(next, child.Key)
					rootFor[child.Key] = root
				default:
					row.Action, row.Reason = "skipped", "unknown Team Assignment value; subtree skipped"
				}
				plan.Rows = append(plan.Rows, row)
				rowIndex[row.Key] = len(plan.Rows) - 1
			}
		}
		frontier = next
	}
	// Check every blank in parent-first order. A blocked parent makes the
	// descendant an expected skip, even if Jira would allow the descendant.
	blocked := map[string]string{}
	for i := range plan.Rows {
		row := &plan.Rows[i]
		if reason := blocked[row.Parent]; reason != "" {
			row.Action, row.Reason = "skipped", "parent "+row.Parent+" was skipped: "+reason
		}
		if row.Action == "would set" {
			metadata, err := client.Metadata(ctx, row.Key)
			if err != nil {
				row.Action, row.Reason = "failed", "read edit metadata: "+err.Error()
			} else {
				option, skip, err := AllowedTeamOption(metadata, scope.FieldID, row.Proposed)
				switch {
				case err != nil:
					row.Action, row.Reason = "failed", err.Error()
				case skip != "":
					row.Action, row.Reason = "skipped", skip
				default:
					row.write = option.Label
				}
			}
		}
		if row.Action == "skipped" || row.Action == "failed" {
			blocked[row.Key] = row.Reason
		}
	}
	return plan, nil
}

func teamJQLField(fieldID string) string {
	return "cf[" + strings.TrimPrefix(fieldID, "customfield_") + "]"
}

func queryTeamChildren(ctx context.Context, client TeamSyncClient, parents []string, fieldID string) (map[string][]TeamIssue, map[string]error, []TeamIssue) {
	grouped := map[string][]TeamIssue{}
	failed := map[string]error{}
	var orphans []TeamIssue
	var query func([]string)
	query = func(keys []string) {
		if len(keys) > 25 {
			query(keys[:25])
			query(keys[25:])
			return
		}
		jql := "parent in (" + strings.Join(keys, ",") + ") ORDER BY key ASC"
		issues, err := client.Search(ctx, jql, fieldID)
		if err != nil {
			if ctx.Err() != nil {
				for _, key := range keys {
					failed[key] = ctx.Err()
				}
			} else if len(keys) > 1 {
				middle := len(keys) / 2
				query(keys[:middle])
				query(keys[middle:])
			} else {
				failed[keys[0]] = err
			}
			return
		}
		allowed := map[string]bool{}
		for _, key := range keys {
			allowed[key] = true
		}
		for _, issue := range issues {
			if allowed[issue.Parent] {
				grouped[issue.Parent] = append(grouped[issue.Parent], issue)
			} else {
				orphans = append(orphans, issue)
			}
		}
	}
	query(parents)
	slices.SortFunc(orphans, func(a, b TeamIssue) int { return strings.Compare(a.Key, b.Key) })
	return grouped, failed, orphans
}

// ApplyTeamSync refreshes each source and branch immediately before a write.
// One failed branch is blocked while other branches continue.
func ApplyTeamSync(ctx context.Context, client TeamSyncClient, scope TeamSyncScope, plan TeamSyncPlan) TeamSyncPlan {
	blocked := map[string]string{}
	rootKeys := make([]string, 0, len(plan.Roots))
	for root := range plan.Roots {
		rootKeys = append(rootKeys, root)
	}
	slices.Sort(rootKeys)
	var rootRows []TeamSyncRow
	for _, root := range rootKeys {
		expected := plan.Roots[root]
		live, err := client.Get(ctx, root, scope.FieldID)
		if err != nil {
			blocked[root] = "re-read selected parent: " + err.Error()
			rootRows = append(rootRows, TeamSyncRow{Key: root, Proposed: expected, Action: "failed", Reason: blocked[root]})
		} else if live.Team.State != "option" || live.Team.Option.ID != expected.ID {
			blocked[root] = "selected parent's Team Assignment changed or became unreadable"
			rootRows = append(rootRows, TeamSyncRow{Key: root, Current: live.Team, Proposed: expected, Action: "skipped", Reason: blocked[root]})
		}
	}
	plan.Rows = append(rootRows, plan.Rows...)
	for i := range plan.Rows {
		row := &plan.Rows[i]
		if row.Parent == "" || row.Action == "failed" || row.Action == "skipped" {
			continue
		}
		if reason := blocked[row.root]; reason != "" {
			row.Action, row.Reason = "skipped", "selected parent "+row.root+": "+reason
			blocked[row.Key] = row.Reason
			continue
		}
		if reason := blocked[row.Parent]; reason != "" {
			row.Action, row.Reason = "skipped", "parent "+row.Parent+": "+reason
			blocked[row.Key] = row.Reason
			continue
		}
		if row.Parent != row.root {
			source, err := client.Get(ctx, row.root, scope.FieldID)
			if err != nil {
				row.Action, row.Reason = "failed", "re-read selected parent: "+err.Error()
				blocked[row.root] = row.Reason
				blocked[row.Key] = row.Reason
				continue
			}
			if source.Team.State != "option" || source.Team.Option.ID != row.Proposed.ID {
				row.Action, row.Reason = "skipped", "selected parent's Team Assignment changed or became unreadable"
				blocked[row.root] = row.Reason
				blocked[row.Key] = row.Reason
				continue
			}
		}
		parent, err := client.Get(ctx, row.Parent, scope.FieldID)
		if err != nil {
			row.Action, row.Reason = "failed", "re-read immediate parent: "+err.Error()
			blocked[row.Key] = row.Reason
			continue
		}
		if parent.Team.State != "option" || parent.Team.Option.ID != row.Proposed.ID {
			row.Action, row.Reason = "skipped", "immediate parent's Team Assignment changed or became unreadable"
			blocked[row.Key] = row.Reason
			continue
		}
		live, err := client.Get(ctx, row.Key, scope.FieldID)
		if err != nil {
			row.Action, row.Reason = "failed", "re-read candidate: "+err.Error()
			blocked[row.Key] = row.Reason
			continue
		}
		row.Current = live.Team
		if live.Parent != row.Parent {
			row.Action, row.Reason = "skipped", "immediate parent changed since planning; subtree skipped"
			blocked[row.Key] = row.Reason
			continue
		}
		switch {
		case live.Team.State == "option" && live.Team.Option.ID == row.Proposed.ID:
			row.Action, row.Reason = "unchanged", ""
		case live.Team.State == "blank":
			metadata, err := client.Metadata(ctx, row.Key)
			if err != nil {
				row.Action, row.Reason = "failed", "re-read edit metadata: "+err.Error()
				blocked[row.Key] = row.Reason
				continue
			}
			option, skip, err := AllowedTeamOption(metadata, scope.FieldID, row.Proposed)
			if err != nil {
				row.Action, row.Reason = "failed", err.Error()
				blocked[row.Key] = row.Reason
				continue
			}
			if skip != "" {
				row.Action, row.Reason = "skipped", skip
				blocked[row.Key] = row.Reason
				continue
			}
			if err := client.Update(ctx, row.Key, scope.FieldID, option.Label); err != nil {
				row.Action, row.Reason = "failed", "update Team Assignment: "+err.Error()
				blocked[row.Key] = row.Reason
				continue
			}
			verified, err := client.Get(ctx, row.Key, scope.FieldID)
			if err != nil || verified.Team.State != "option" || verified.Team.Option.ID != row.Proposed.ID {
				row.Action, row.Reason = "failed", "could not verify Team Assignment after update"
				if err != nil {
					row.Reason += ": " + err.Error()
				}
				blocked[row.Key] = row.Reason
				continue
			}
			row.Action, row.Reason = "changed", ""
		default:
			row.Action, row.Reason = "skipped", "explicit or unreadable Team Assignment retained; subtree skipped"
			blocked[row.Key] = row.Reason
		}
	}
	return plan
}
