package cmd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/dash"
)

func TestDashMDPlanningMatchesGoldenAndRoute(t *testing.T) {
	saveQueryFlags(t)
	goldenHome(t, "")
	fixture := filepath.Join("..", "dash", "testdata", "planning_fixture.json")
	v, err := dash.LoadFixture(fixture)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(nil)
	h, err := dash.NewHandler(dash.HandlerOptions{Source: dash.StaticSource{V: v}, Host: srv.Listener.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = h
	srv.Start()
	t.Cleanup(srv.Close)
	for _, tc := range []struct{ query, golden string }{
		{"", "planning_extract.golden.md"},
		{"status_category:todo", "planning_extract_query.golden.md"},
	} {
		saveQueryFlags(t)
		dashFixture, dashMD, dashView, dashBoard, dashQuery = fixture, true, "planning", "42", tc.query
		passed := []string{"view", "board"}
		if tc.query != "" {
			passed = append(passed, "query")
		}
		md, err := runDashOut(t, passedFlags(passed...))
		if err != nil {
			t.Fatal(err)
		}
		golden, err := os.ReadFile(filepath.Join("..", "dash", "testdata", tc.golden))
		if err != nil {
			t.Fatal(err)
		}
		if md != string(golden) {
			t.Errorf("CLI differs from %s:\n%s", tc.golden, md)
		}
		params := url.Values{"view": {"planning"}, "board": {"42"}, "q": {tc.query}}
		resp, err := http.Get(srv.URL + dash.ExtractPath + "?" + params.Encode())
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || md != string(body) {
			t.Errorf("CLI and route differ: HTTP %d\n%s\n---\n%s", resp.StatusCode, md, body)
		}
	}
}
