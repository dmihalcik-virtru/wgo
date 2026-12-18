package jira

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseSprintsSingleDocument(t *testing.T) {
	raw := `{"sprints":[
		{"id":1042,"name":"Platform Sprint 6","goal":"Release prep","state":"closed",
		 "startDate":"2026-06-05T14:49:34.525Z","endDate":"2026-06-24T16:00:00.000Z"}
	]}`
	sprints, err := parseSprints([]byte(raw))
	require.NoError(t, err)
	require.Len(t, sprints, 1)
	assert.Equal(t, 1042, sprints[0].ID)
	assert.Equal(t, "Platform Sprint 6", sprints[0].Name)
	assert.Equal(t, "closed", sprints[0].State)
	assert.False(t, sprints[0].EndDate.IsZero(), "end date should parse")
	assert.Equal(t, 2026, sprints[0].EndDate.Year())
}

func TestParseSprintsPage(t *testing.T) {
	raw := `{"sprints":[{"id":1,"name":"A"},{"id":2,"name":"B"},{"id":3,"name":"C"}],"total":3,"isLast":true}`
	sprints, err := parseSprints([]byte(raw))
	require.NoError(t, err)
	require.Len(t, sprints, 3)
	ids := []int{sprints[0].ID, sprints[1].ID, sprints[2].ID}
	assert.Equal(t, []int{1, 2, 3}, ids)
}

func TestQuoteJQLEscapesQuotes(t *testing.T) {
	assert.Equal(t, `'o\'brien'`, quoteJQL("o'brien"))
	assert.Equal(t, `'a\\b\'c'`, quoteJQL(`a\b'c`))
	got := SprintTicketsJQL(1, []string{"o'brien"}, false)
	assert.Contains(t, got, `assignee in ('o\'brien')`)
}
