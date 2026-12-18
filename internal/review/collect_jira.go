package review

import (
	"context"
	"encoding/json"
	"math"

	"github.com/dmihalcik-virtru/wgo/internal/jira"
)

// JiraAPI is the minimal read-only Jira interface needed by Collector.
type JiraAPI interface {
	SiteHost(ctx context.Context) (string, error)
	SearchKeys(ctx context.Context, jql string) ([]string, error)
	BulkGet(ctx context.Context, keys []string, fields string) ([]jira.BulkIssueResult, error)
	DiscoverFields(ctx context.Context, sampleKey string) (jira.FieldIDs, error)
}

// DefaultJiraAPI wraps internal/jira (which invokes twg).
type DefaultJiraAPI struct{}

func (DefaultJiraAPI) SiteHost(ctx context.Context) (string, error) {
	return jira.SiteHostContext(ctx)
}

func (DefaultJiraAPI) SearchKeys(ctx context.Context, jql string) ([]string, error) {
	raw, err := jira.SearchIssuesJSONContext(ctx, jql, []string{"key"}, math.MaxInt)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(raw))
	for _, item := range raw {
		var row struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(item, &row); err == nil && row.Key != "" {
			keys = append(keys, row.Key)
		}
	}
	return keys, nil
}

func (DefaultJiraAPI) BulkGet(ctx context.Context, keys []string, fields string) ([]jira.BulkIssueResult, error) {
	return jira.BulkGetIssuesJSONContext(ctx, keys, fields)
}

func (DefaultJiraAPI) DiscoverFields(ctx context.Context, sampleKey string) (jira.FieldIDs, error) {
	return jira.DiscoverFieldIDsContext(ctx, sampleKey)
}
