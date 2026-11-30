package jira

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const syncField = "customfield_10001"

func syncOption(id, label string) TeamValue {
	return TeamValue{State: "option", Option: TeamOption{ID: id, Label: label}}
}

func syncMetadata(id, label string) []byte {
	return []byte(fmt.Sprintf(`{"fields":[{"id":"%s","name":"Team Assignment","allowedValues":[{"id":%q,"value":%q}]}]}`, syncField, id, label))
}

type syncFake struct {
	issues     map[string]TeamIssue
	metadata   map[string][]byte
	queryFails map[string]bool
	updateFail map[string]bool
	getFail    map[string]bool
	updates    []string
	searches   []string
}

func (f *syncFake) Get(_ context.Context, key, _ string) (TeamIssue, error) {
	if f.getFail[key] {
		return TeamIssue{}, errors.New("read permission denied")
	}
	issue, ok := f.issues[key]
	if !ok {
		return TeamIssue{}, errors.New("issue not found")
	}
	return issue, nil
}

func (f *syncFake) Search(_ context.Context, jql, _ string) ([]TeamIssue, error) {
	f.searches = append(f.searches, jql)
	var issues []TeamIssue
	if strings.HasPrefix(jql, "issuetype = Epic") {
		for _, issue := range f.issues {
			if issue.Type == "Epic" && issue.Team.Option.Label == "Signet" {
				issues = append(issues, issue)
			}
		}
	} else {
		keys := strings.TrimPrefix(strings.SplitN(jql, ")", 2)[0], "parent in (")
		parents := strings.Split(keys, ",")
		for _, parent := range parents {
			if f.queryFails[parent] {
				return nil, fmt.Errorf("cannot query %s", parent)
			}
		}
		for _, issue := range f.issues {
			if slices.Contains(parents, issue.Parent) {
				issues = append(issues, issue)
			}
		}
	}
	// The service must produce stable order even when Jira does not.
	slices.Reverse(issues)
	return issues, nil
}

func (f *syncFake) Metadata(_ context.Context, key string) ([]byte, error) {
	if raw, ok := f.metadata[key]; ok {
		return raw, nil
	}
	return syncMetadata("1", "Signet"), nil
}

func (f *syncFake) Update(_ context.Context, key, field, label string) error {
	f.updates = append(f.updates, key+" "+field+"="+label)
	if f.updateFail[key] {
		return errors.New("edit permission denied")
	}
	issue := f.issues[key]
	issue.Team = syncOption("1", label)
	f.issues[key] = issue
	return nil
}

func syncFixture() *syncFake {
	return &syncFake{issues: map[string]TeamIssue{
		"TEAM-1": {Key: "TEAM-1", Type: "Epic", Team: syncOption("1", "Signet")},
		"TEAM-2": {Key: "TEAM-2", Parent: "TEAM-1", Type: "Epic", Team: TeamValue{State: "blank"}},
		"TEAM-3": {Key: "TEAM-3", Parent: "TEAM-1", Type: "Task", Team: syncOption("1", "Signet")},
		"TEAM-4": {Key: "TEAM-4", Parent: "TEAM-1", Type: "Epic", Team: syncOption("2", "Other")},
		"TEAM-5": {Key: "TEAM-5", Parent: "TEAM-1", Type: "Task", Team: TeamValue{State: "missing"}},
		"TEAM-6": {Key: "TEAM-6", Parent: "TEAM-2", Type: "Task", Team: TeamValue{State: "blank"}},
		"TEAM-7": {Key: "TEAM-7", Parent: "TEAM-4", Type: "Task", Team: TeamValue{State: "blank"}},
		"TEAM-8": {Key: "TEAM-8", Parent: "TEAM-3", Type: "Sub-task", Team: TeamValue{State: "blank"}},
	}, metadata: map[string][]byte{}, queryFails: map[string]bool{}, updateFail: map[string]bool{}, getFail: map[string]bool{}}
}

func syncRows(plan TeamSyncPlan) map[string]TeamSyncRow {
	rows := map[string]TeamSyncRow{}
	for _, row := range plan.Rows {
		rows[row.Key] = row
	}
	return rows
}

func TestTeamSyncFieldDiscoveryAndValues(t *testing.T) {
	ids, err := DiscoverFieldIDs([]byte(`{"fields":[{"id":"customfield_1","name":"Team"},{"id":"customfield_2","name":"Team Assignment"}]}`))
	require.NoError(t, err)
	assert.Equal(t, "customfield_2", ids.Team)
	id, err := DiscoverTeamAssignmentFieldID([]byte(`{"fields":[{"id":"customfield_1","name":"Team"},{"id":"customfield_2","name":"Team Assignment"}]}`))
	require.NoError(t, err)
	assert.Equal(t, "customfield_2", id)
	_, err = DiscoverTeamAssignmentFieldID([]byte(`{"fields":[{"id":"customfield_1","name":"Team Assignment"},{"id":"customfield_2","name":"Team Assignment"}]}`))
	require.ErrorContains(t, err, "found 2")
	_, err = DiscoverTeamAssignmentFieldID([]byte(`{"fields":[{"id":"customfield_1","name":"Team"}]}`))
	require.ErrorContains(t, err, "found 0")

	for _, tc := range []struct {
		name, field, state, id, label string
	}{
		{"absent", "", "missing", "", ""},
		{"null", `"customfield_10001":null`, "blank", "", ""},
		{"option", `"customfield_10001":{"id":"1","value":"Signet"}`, "option", "1", "Signet"},
		{"unreadable", `"customfield_10001":[{"id":"1","value":"Signet"}]`, "unreadable", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"key":"TEAM-2","parent":{"key":"TEAM-1"}`
			if tc.field != "" {
				raw += "," + tc.field
			}
			raw += "}"
			issue, err := ParseTeamIssue([]byte(raw), syncField)
			require.NoError(t, err)
			assert.Equal(t, "TEAM-1", issue.Parent)
			assert.Equal(t, tc.state, issue.Team.State)
			assert.Equal(t, tc.id, issue.Team.Option.ID)
			assert.Equal(t, tc.label, issue.Team.Option.Label)
		})
	}
	_, skip, err := AllowedTeamOption(syncMetadata("2", "Other"), syncField, TeamOption{ID: "1", Label: "Signet"})
	require.NoError(t, err)
	assert.Contains(t, skip, "unavailable")
	_, skip, err = AllowedTeamOption([]byte(`{"fields":[]}`), syncField, TeamOption{ID: "1", Label: "Signet"})
	require.NoError(t, err)
	assert.Contains(t, skip, "not editable")
	_, skip, err = AllowedTeamOption([]byte(`{"fields":[{"id":"customfield_10001","name":"Team Assignment","operations":["add"],"allowedValues":[{"id":"1","value":"Signet"}]}]}`), syncField, TeamOption{ID: "1", Label: "Signet"})
	require.NoError(t, err)
	assert.Contains(t, skip, "cannot be set")
}

func TestTeamSyncPreviewApplyAndIdempotence(t *testing.T) {
	fake := syncFixture()
	ctx := context.Background()
	scope := TeamSyncScope{Parent: "TEAM-1", FieldID: syncField}
	plan, err := PlanTeamSync(ctx, fake, scope)
	require.NoError(t, err)
	assert.Empty(t, fake.updates, "preview must never write")
	rows := syncRows(plan)
	assert.Equal(t, "would set", rows["TEAM-2"].Action)
	assert.Equal(t, "unchanged", rows["TEAM-3"].Action)
	assert.Equal(t, "skipped", rows["TEAM-4"].Action)
	assert.Equal(t, "skipped", rows["TEAM-5"].Action)
	assert.Equal(t, "would set", rows["TEAM-6"].Action)
	assert.Equal(t, "would set", rows["TEAM-8"].Action)
	assert.NotContains(t, rows, "TEAM-7", "different child team's subtree is a boundary")
	assert.Equal(t, TeamSyncCounts{WouldSet: 3, Unchanged: 1, Skipped: 2}, plan.Counts())

	plan = ApplyTeamSync(ctx, fake, scope, plan)
	assert.Equal(t, TeamSyncCounts{Changed: 3, Unchanged: 1, Skipped: 2}, plan.Counts())
	assert.Len(t, fake.updates, 3)
	assert.Equal(t, "TEAM-2 "+syncField+"=Signet", fake.updates[0], "parents update before descendants")

	second, err := PlanTeamSync(ctx, fake, scope)
	require.NoError(t, err)
	second = ApplyTeamSync(ctx, fake, scope, second)
	assert.Equal(t, TeamSyncCounts{Unchanged: 4, Skipped: 2}, second.Counts())
	assert.Len(t, fake.updates, 3, "second apply sends no updates")
}

func TestTeamSyncTeamScopeOverlapAndJQLQuoting(t *testing.T) {
	fake := syncFixture()
	// A selected child epic is not visited twice through another root.
	issue := fake.issues["TEAM-3"]
	issue.Type = "Epic"
	fake.issues["TEAM-3"] = issue
	fake.issues["TEAM-10"] = TeamIssue{Key: "TEAM-10", Type: "Epic", Team: syncOption("1", "Signet")}
	fake.issues["TEAM-11"] = TeamIssue{Key: "TEAM-11", Parent: "TEAM-10", Type: "Task", Team: TeamValue{State: "blank"}}
	plan, err := PlanTeamSync(context.Background(), fake, TeamSyncScope{Team: "Signet", FieldID: syncField})
	require.NoError(t, err)
	rows := syncRows(plan)
	assert.NotContains(t, rows, "TEAM-3")
	assert.Equal(t, "would set", rows["TEAM-8"].Action)
	assert.Equal(t, "would set", rows["TEAM-11"].Action, "team scope includes another matching epic")
	assert.Contains(t, fake.searches[0], "cf[10001] = 'Signet'")
	assert.Equal(t, "'Bob\\'s \\\\ Team'", quoteJQL(`Bob's \ Team`))
}

func TestTeamSyncPartialFailuresAndLiveOverride(t *testing.T) {
	fake := syncFixture()
	fake.updateFail["TEAM-2"] = true
	ctx := context.Background()
	scope := TeamSyncScope{Parent: "TEAM-1", FieldID: syncField}
	plan, err := PlanTeamSync(ctx, fake, scope)
	require.NoError(t, err)
	plan = ApplyTeamSync(ctx, fake, scope, plan)
	rows := syncRows(plan)
	assert.Equal(t, "failed", rows["TEAM-2"].Action)
	assert.Equal(t, "skipped", rows["TEAM-6"].Action)
	assert.Equal(t, "changed", rows["TEAM-8"].Action, "unrelated branch continues")
	assert.Equal(t, 1, plan.Counts().Failed)

	fake = syncFixture()
	plan, err = PlanTeamSync(ctx, fake, scope)
	require.NoError(t, err)
	root := fake.issues["TEAM-1"]
	root.Team = syncOption("2", "Other")
	fake.issues["TEAM-1"] = root
	plan = ApplyTeamSync(ctx, fake, scope, plan)
	assert.Empty(t, fake.updates)
	assert.Equal(t, "skipped", syncRows(plan)["TEAM-2"].Action)

	fake = syncFixture()
	plan, err = PlanTeamSync(ctx, fake, scope)
	require.NoError(t, err)
	child := fake.issues["TEAM-2"]
	child.Team = syncOption("2", "Other")
	fake.issues["TEAM-2"] = child
	plan = ApplyTeamSync(ctx, fake, scope, plan)
	rows = syncRows(plan)
	assert.Equal(t, "skipped", rows["TEAM-2"].Action)
	assert.Equal(t, "skipped", rows["TEAM-6"].Action)
	assert.Equal(t, "changed", rows["TEAM-8"].Action)
	assert.Equal(t, []string{"TEAM-8 " + syncField + "=Signet"}, fake.updates)
}

func TestTeamSyncUnavailableOptionAndQueryFailure(t *testing.T) {
	fake := syncFixture()
	fake.metadata["TEAM-2"] = syncMetadata("2", "Other")
	fake.queryFails["TEAM-3"] = true
	plan, err := PlanTeamSync(context.Background(), fake, TeamSyncScope{Parent: "TEAM-1", FieldID: syncField})
	require.NoError(t, err)
	rows := syncRows(plan)
	assert.Equal(t, "skipped", rows["TEAM-2"].Action)
	assert.Contains(t, rows["TEAM-2"].Reason, "unavailable")
	assert.Equal(t, "skipped", rows["TEAM-6"].Action)
	assert.Equal(t, "failed", rows["TEAM-3"].Action)
}

func TestTeamSyncFailedSourceRefreshIsFailure(t *testing.T) {
	fake := syncFixture()
	scope := TeamSyncScope{Parent: "TEAM-1", FieldID: syncField}
	plan, err := PlanTeamSync(context.Background(), fake, scope)
	require.NoError(t, err)
	fake.getFail["TEAM-1"] = true
	plan = ApplyTeamSync(context.Background(), fake, scope, plan)
	assert.Empty(t, fake.updates)
	assert.Greater(t, plan.Counts().Failed, 0)
	assert.Equal(t, "failed", syncRows(plan)["TEAM-1"].Action)
}

func TestTeamSyncTwgUpdateOnlyCustomField(t *testing.T) {
	args := fakeTwg(t, v2(t, map[string]string{"key": "TEAM-2"}))
	require.NoError(t, (twgTeamSyncClient{}).Update(context.Background(), "TEAM-2", syncField, "Signet"))
	assert.Equal(t, []string{"jira", "workitem", "update", "--id", "TEAM-2", "--field", syncField + `="Signet"`, "-o", "json", "--output-summary", "none"}, readArgs(t, args))
}

func TestTeamSyncSearchPaginates(t *testing.T) {
	// The same cursor path is used for epic selection and each descendant batch.
	first := v2(t, map[string]any{"issues": []any{map[string]any{"key": "TEAM-2", "parent": map[string]string{"key": "TEAM-1"}, syncField: nil}}, "pageInfo": map[string]any{"hasNextPage": true, "nextCursor": "next"}})
	second := v2(t, map[string]any{"issues": []any{map[string]any{"key": "TEAM-3", "parent": map[string]string{"key": "TEAM-1"}, syncField: nil}}, "pageInfo": map[string]any{"hasNextPage": false}})
	dir := t.TempDir()
	firstPath, secondPath := filepath.Join(dir, "first.json"), filepath.Join(dir, "second.json")
	require.NoError(t, os.WriteFile(firstPath, first, 0o644))
	require.NoError(t, os.WriteFile(secondPath, second, 0o644))
	withFakeTwg(t, `case "$*" in *'--after next'*) /bin/cat '`+secondPath+`' ;; *) /bin/cat '`+firstPath+`' ;; esac`)
	issues, err := (twgTeamSyncClient{}).Search(context.Background(), "parent in (TEAM-1)", syncField)
	require.NoError(t, err)
	require.Len(t, issues, 2)
	assert.Equal(t, "TEAM-2", issues[0].Key)
	assert.Equal(t, "TEAM-3", issues[1].Key)
}
