package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetJSONContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertCommonHeaders(t, r)
		assert.Equal(t, "/search/issues", r.URL.Path)
		assert.Equal(t, "author:alice", r.URL.Query().Get("q"))
		_, _ = w.Write([]byte(`{"total_count":1,"items":[{"number":42}]}`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv, "o/r")

	var out struct {
		TotalCount int `json:"total_count"`
		Items      []struct {
			Number int `json:"number"`
		} `json:"items"`
	}
	require.NoError(t, c.GetJSONContext(context.Background(), "/search/issues?q=author:alice", &out))
	assert.Equal(t, 1, out.TotalCount)
	require.Len(t, out.Items, 1)
	assert.Equal(t, 42, out.Items[0].Number)
}

func TestGetPaginatedJSONContext(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertCommonHeaders(t, r)
		switch r.URL.Query().Get("page") {
		case "", "1":
			w.Header().Set("Link", fmt.Sprintf(`<%s/user/teams?page=2>; rel="next", <%s/user/teams?page=2>; rel="last"`, srv.URL, srv.URL))
			_, _ = w.Write([]byte(`[{"slug":"alpha"},{"slug":"beta"}]`))
		case "2":
			w.Header().Set("Link", fmt.Sprintf(`<%s/user/teams?page=1>; rel="prev"`, srv.URL))
			_, _ = w.Write([]byte(`[{"slug":"gamma"}]`))
		default:
			t.Fatalf("unexpected page %q", r.URL.Query().Get("page"))
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv, "o/r")

	raw, err := c.GetPaginatedJSONContext(context.Background(), "/user/teams")
	require.NoError(t, err)
	require.Len(t, raw, 3)

	var slugs []string
	for _, item := range raw {
		var row struct {
			Slug string `json:"slug"`
		}
		require.NoError(t, json.Unmarshal(item, &row))
		slugs = append(slugs, row.Slug)
	}
	assert.Equal(t, []string{"alpha", "beta", "gamma"}, slugs)
}

func TestGetPaginatedJSONContext_RejectsCrossHostLink(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<https://evil.example/steal>; rel="next"`)
		_, _ = w.Write([]byte(`[{"slug":"alpha"}]`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv, "o/r")

	_, err := c.GetPaginatedJSONContext(context.Background(), "/user/teams")
	require.ErrorContains(t, err, "cross-host pagination link")
}
