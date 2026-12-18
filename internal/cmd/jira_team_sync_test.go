package cmd

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/jira"
	"github.com/dmihalcik-virtru/wgo/internal/jiracache"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type teamSyncCmdFake struct {
	metadata []byte
	reads    int
	updates  int
	issues   map[string]jira.TeamIssue
}

func (f *teamSyncCmdFake) Get(_ context.Context, key, _ string) (jira.TeamIssue, error) {
	issue, ok := f.issues[key]
	if !ok {
		return jira.TeamIssue{}, fmt.Errorf("missing %s", key)
	}
	return issue, nil
}

func (f *teamSyncCmdFake) Search(_ context.Context, jql, _ string) ([]jira.TeamIssue, error) {
	if strings.HasPrefix(jql, "issuetype = Epic") {
		return []jira.TeamIssue{f.issues["TEAM-1"]}, nil
	}
	if strings.Contains(jql, "TEAM-1") {
		return []jira.TeamIssue{f.issues["TEAM-2"]}, nil
	}
	return nil, nil
}

func (f *teamSyncCmdFake) Metadata(context.Context, string) ([]byte, error) {
	f.reads++
	return f.metadata, nil
}

func (f *teamSyncCmdFake) Update(_ context.Context, key, _, label string) error {
	f.updates++
	issue := f.issues[key]
	issue.Team = jira.TeamValue{State: "option", Option: jira.TeamOption{ID: "1", Label: label}}
	f.issues[key] = issue
	return nil
}

func cmdSyncFake() *teamSyncCmdFake {
	return &teamSyncCmdFake{
		metadata: []byte(`{"fields":[{"id":"customfield_10001","name":"Team Assignment","allowedValues":[{"id":"1","value":"Signet"}]}]}`),
		issues: map[string]jira.TeamIssue{
			"TEAM-1": {Key: "TEAM-1", Type: "Epic", Team: jira.TeamValue{State: "option", Option: jira.TeamOption{ID: "1", Label: "Signet"}}},
			"TEAM-2": {Key: "TEAM-2", Parent: "TEAM-1", Type: "Task", Team: jira.TeamValue{State: "blank"}},
		},
	}
}

func TestTeamSyncConfiguredFieldWinsOverDiscovery(t *testing.T) {
	jiraHome(t, "[jira]\nsite = \"jira.example\"\n[jira.fields]\nteam = \"customfield_12345\"\n")
	fake := cmdSyncFake()
	id, err := resolveTeamSyncField(context.Background(), fake, "jira.example", "TEAM-1")
	require.NoError(t, err)
	assert.Equal(t, "customfield_12345", id)
	assert.Zero(t, fake.reads)
}

func TestTeamSyncCachedFieldWinsOverDiscovery(t *testing.T) {
	jiraHome(t, "[jira]\nsite = \"jira.example\"\n")
	require.NoError(t, jiracache.WriteFieldsForSite("jira.example", jiracache.Fields{Team: "customfield_10001", TeamAssignmentVerified: true}))
	fake := cmdSyncFake()
	id, err := resolveTeamSyncField(context.Background(), fake, "jira.example", "TEAM-1")
	require.NoError(t, err)
	assert.Equal(t, "customfield_10001", id)
	assert.Zero(t, fake.reads)
}

func TestTeamSyncRechecksLegacyCacheBeforeWriting(t *testing.T) {
	jiraHome(t, "[jira]\nsite = \"jira.example\"\n")
	require.NoError(t, jiracache.WriteFieldsForSite("jira.example", jiracache.Fields{Team: "customfield_20000"}))
	fake := cmdSyncFake()
	fake.metadata = []byte(`{"fields":[{"id":"customfield_20000","name":"Team"},{"id":"customfield_10001","name":"Team Assignment"}]}`)
	id, err := resolveTeamSyncField(context.Background(), fake, "jira.example", "TEAM-1")
	require.NoError(t, err)
	assert.Equal(t, "customfield_10001", id)
	assert.Equal(t, 1, fake.reads)
}

func TestTeamSyncDiscoversExactFieldAndRejectsAmbiguity(t *testing.T) {
	jiraHome(t, "[jira]\nsite = \"jira.example\"\n")
	fake := cmdSyncFake()
	fake.metadata = []byte(`{"fields":[{"id":"customfield_20000","name":"Team"},{"id":"customfield_10001","name":"Team Assignment"}]}`)
	id, err := resolveTeamSyncField(context.Background(), fake, "jira.example", "TEAM-1")
	require.NoError(t, err)
	assert.Equal(t, "customfield_10001", id)
	assert.Equal(t, 1, fake.reads)
	cached, fresh := jiracache.ReadFieldsForSite("jira.example", jiracache.FieldsTTL)
	assert.True(t, fresh)
	assert.Equal(t, id, cached.Team)
	assert.True(t, cached.TeamAssignmentVerified)

	// A new site has no cached choice to hide duplicate display names.
	fake.metadata = []byte(`{"fields":[{"id":"customfield_10001","name":"Team Assignment"},{"id":"customfield_20000","name":"Team Assignment"}]}`)
	_, err = resolveTeamSyncField(context.Background(), fake, "other.example", "TEAM-1")
	require.ErrorContains(t, err, "found 2")
}

func TestJiraTeamSyncPreviewAndApply(t *testing.T) {
	jiraHome(t, "[jira]\nsite = \"jira.example\"\n[jira.fields]\nteam = \"customfield_10001\"\n")
	fake := cmdSyncFake()
	var out bytes.Buffer
	require.NoError(t, runJiraTeamSync(context.Background(), jiraTeamSyncOptions{team: "Signet"}, fake, &out))
	assert.Zero(t, fake.updates)
	assert.Contains(t, out.String(), "TEAM-2  TEAM-1  (blank)  Signet  would set")
	out.Reset()
	require.NoError(t, runJiraTeamSync(context.Background(), jiraTeamSyncOptions{epic: "TEAM-1"}, fake, &out))
	assert.Zero(t, fake.updates)
	assert.Contains(t, out.String(), "TEAM-2  TEAM-1  (blank)  Signet  would set")
	assert.Contains(t, out.String(), "Would set: 1")
	out.Reset()
	require.NoError(t, runJiraTeamSync(context.Background(), jiraTeamSyncOptions{parent: "TEAM-1", apply: true}, fake, &out))
	assert.Equal(t, 1, fake.updates)
	assert.Contains(t, out.String(), "Changed: 1")
	out.Reset()
	require.NoError(t, runJiraTeamSync(context.Background(), jiraTeamSyncOptions{parent: "TEAM-1", apply: true}, fake, &out))
	assert.Equal(t, 1, fake.updates)
	assert.Contains(t, out.String(), "Unchanged: 1")
}

func TestJiraTeamSyncCommandRegistered(t *testing.T) {
	command, _, err := rootCmd.Find([]string{"jira", "team", "sync"})
	require.NoError(t, err)
	assert.Equal(t, "sync", command.Name())
	assert.NotNil(t, command.Flags().Lookup("apply"))
}

func TestJiraTeamSyncScopeValidation(t *testing.T) {
	for _, opts := range []jiraTeamSyncOptions{{}, {parent: "TEAM-1", team: "Signet"}, {parent: "bad"}} {
		var out bytes.Buffer
		err := runJiraTeamSync(context.Background(), opts, cmdSyncFake(), &out)
		require.Error(t, err)
		assert.Empty(t, out.String())
	}
}
