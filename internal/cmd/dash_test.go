package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/dash"
	"github.com/dmihalcik-virtru/wgo/internal/github"
	"github.com/dmihalcik-virtru/wgo/internal/launch"
)

func TestDashRejectsBadFlags(t *testing.T) {
	oldJSON, oldDays, oldPort, oldRefresh := dashJSON, dashDays, dashPort, dashRefresh
	t.Cleanup(func() { dashJSON, dashDays, dashPort, dashRefresh = oldJSON, oldDays, oldPort, oldRefresh })
	dashJSON, dashDays, dashPort = false, dash.DefaultDays, 0
	if err := runDash(context.Background(), &bytes.Buffer{}, noDashFlags); err == nil || !strings.Contains(err.Error(), "--port") {
		t.Fatalf("want a --port error, got %v", err)
	}
	dashPort, dashDays = DefaultDashPort, 0
	if err := runDash(context.Background(), &bytes.Buffer{}, noDashFlags); err == nil || !strings.Contains(err.Error(), "--days") {
		t.Fatalf("want a --days error, got %v", err)
	}
	// --refresh only means something for the one-shot --json snapshot.
	dashDays, dashRefresh = dash.DefaultDays, true
	if err := runDash(context.Background(), &bytes.Buffer{}, noDashFlags); err == nil || !strings.Contains(err.Error(), "wgo dash --json --refresh") {
		t.Fatalf("want a --refresh error suggesting --json, got %v", err)
	}
}

func TestListenDashBindsLoopbackOnly(t *testing.T) {
	ln, err := listenDash(0)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	host, _, _ := net.SplitHostPort(ln.Addr().String())
	if host != "127.0.0.1" {
		t.Fatalf("bound %s, want 127.0.0.1 only", ln.Addr())
	}
}

func TestListenDashBusyPortSuggestsPort(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	ln, err := listenDash(port)
	if err == nil {
		ln.Close()
		t.Fatal("listenDash succeeded on a busy port")
	}
	msg := err.Error()
	if !strings.Contains(msg, "already in use") || !strings.Contains(msg, "wgo dash --port") || !strings.Contains(msg, strconv.Itoa(port)) {
		t.Fatalf("busy-port error should name the port and suggest --port, got %q", msg)
	}
}

// A server on the wildcard address also answers on loopback, so it makes the
// port busy even though 127.0.0.1:P itself would bind on macOS.
func TestListenDashBusyWildcardPort(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", "[::]:0"} {
		busy, err := net.Listen("tcp", addr)
		if err != nil {
			t.Logf("%s: %v (skipped)", addr, err)
			continue
		}
		port := busy.Addr().(*net.TCPAddr).Port
		ln, err := listenDash(port)
		busy.Close()
		if err == nil {
			ln.Close()
			t.Errorf("listenDash(%d) succeeded while %s held the port", port, busy.Addr())
			continue
		}
		if !strings.Contains(err.Error(), "already in use") {
			t.Errorf("%s: want a busy-port error, got %q", addr, err)
		}
	}
}

func TestBusyPortErrorStaysInRange(t *testing.T) {
	if msg := busyPortError("127.0.0.1:65535", 65535).Error(); !strings.Contains(msg, "--port 65534") {
		t.Fatalf("busy 65535 should suggest 65534, got %q", msg)
	}
}

type nilSource struct{}

func (nilSource) Current() *dash.View { return nil }

// syncBuffer is a goroutine-safe writer for the server's output.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestServeDashServesRefreshesOpensAndStops(t *testing.T) {
	var opened []string
	old := openInBrowser
	openInBrowser = func(u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { openInBrowser = old })

	ln, err := listenDash(0)
	if err != nil {
		t.Fatal(err)
	}
	url := "http://" + ln.Addr().String() + "/"
	var refreshes atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	out := &syncBuffer{}
	done := make(chan error, 1)
	go func() {
		done <- serveDash(ctx, out, ln, dashServer{
			source:   nilSource{},
			refresh:  func(context.Context) error { refreshes.Add(1); return nil },
			interval: 10 * time.Millisecond,
			open:     true,
		})
	}()

	// The page answers before any snapshot exists.
	var resp *http.Response
	for i := 0; i < 100; i++ {
		if resp, err = http.Get(url); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "wgo dash") {
		t.Fatalf("GET / = %d", resp.StatusCode)
	}
	resp, err = http.Get(url + "api/snapshot")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"loading"`) {
		t.Fatalf("snapshot before any refresh should be loading, got %s", body)
	}
	// Read-only: no POST anywhere.
	resp, err = http.Post(url+"api/snapshot", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d, want 405", resp.StatusCode)
	}

	deadline := time.Now().Add(5 * time.Second)
	for refreshes.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if refreshes.Load() < 2 {
		t.Fatalf("refresh loop ran %d times, want repeated refreshes", refreshes.Load())
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serveDash: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serveDash did not stop after cancel")
	}
	if len(opened) != 1 || opened[0] != url {
		t.Fatalf("opened %v, want [%s]", opened, url)
	}
	if !strings.Contains(out.String(), url) || !strings.Contains(out.String(), "stopped") {
		t.Fatalf("output = %q", out.String())
	}
	if _, err := http.Get(url); err == nil {
		t.Fatal("server still answering after shutdown")
	}
}

func TestServeDashNoOpen(t *testing.T) {
	old := openInBrowser
	openInBrowser = func(string) error { t.Error("opened a browser with open=false"); return nil }
	t.Cleanup(func() { openInBrowser = old })
	ln, err := listenDash(0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := serveDash(ctx, io.Discard, ln, dashServer{
		source:   nilSource{},
		refresh:  func(context.Context) error { return nil },
		interval: time.Second,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestServeDashReportsReviewScanErrors(t *testing.T) {
	runs := t.TempDir()
	if err := os.MkdirAll(filepath.Join(runs, "corrupt"), 0o755); err != nil { // a run with no ledger
		t.Fatal(err)
	}
	ix := dash.NewReviewIndex(runs)
	ln, err := listenDash(0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errOut := &syncBuffer{}
	var ticks atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- serveDash(ctx, io.Discard, ln, dashServer{
			source:   nilSource{},
			reviews:  ix,
			refresh:  func(context.Context) error { ticks.Add(1); return nil },
			interval: 5 * time.Millisecond,
			errOut:   errOut,
		})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for ticks.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := errOut.String()
	if strings.Count(got, "review run corrupt") != 1 {
		t.Fatalf("scan error should be printed once, got %q", got)
	}
	if errs := ix.Errors(); len(errs) != 1 {
		t.Fatalf("index errors = %v", errs)
	}
}

// A refresh that panics must not take the server down, and a failure that
// repeats every tick is printed once, then once more when it clears.
func TestServeDashSurvivesPanicsAndPrintsFailuresOnce(t *testing.T) {
	ln, err := listenDash(0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errOut := &syncBuffer{}
	var ticks atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- serveDash(ctx, io.Discard, ln, dashServer{
			source: nilSource{},
			refresh: func(context.Context) error {
				switch n := ticks.Add(1); {
				case n == 1:
					panic("boom")
				case n < 5:
					return errors.New("jj unavailable")
				default:
					return nil
				}
			},
			interval: 5 * time.Millisecond,
			errOut:   errOut,
		})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for ticks.Load() < 6 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := errOut.String()
	if ticks.Load() < 6 || !strings.Contains(got, "refresh panicked: boom") {
		t.Fatalf("ticks %d; the loop should outlive a panic: %q", ticks.Load(), got)
	}
	if strings.Count(got, "refresh failed: jj unavailable") != 1 || strings.Count(got, "refresh is working again") != 1 {
		t.Fatalf("a repeated failure should be printed once, and its recovery once: %q", got)
	}
}

// TestDashFetchersAbsentIntegrations: with no GitHub credentials, no gh and no
// twg, --refresh has nothing to fetch with, so it skips those lookups instead
// of failing every run.
func TestDashFetchersAbsentIntegrations(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	f := dashFetchers()
	if f.PR != nil || f.Issue != nil || f.Jira != nil || f.Inventory != nil || f.Sprints != nil {
		t.Fatalf("fetchers without any integration: %+v", f)
	}
	want := map[dash.JobKind]string{
		dash.JobPR:        "no GitHub token or gh",
		dash.JobIssue:     "no GitHub token or gh",
		dash.JobInventory: "no GitHub token or gh",
		dash.JobIdentity:  "no GitHub token or gh",
		dash.JobJira:      "twg not found on PATH or at ~/.local/bin/twg",
		dash.JobSprints:   "twg not found on PATH or at ~/.local/bin/twg",
	}
	for k, why := range want {
		if f.Missing[k] != why {
			t.Fatalf("Missing[%s] = %q, want %q", k, f.Missing[k], why)
		}
	}
}

// noDashFlags is a flagChanged for runDash with no flags passed.
func noDashFlags(string) bool { return false }

// saveDashFlags restores the dash flag variables when the test ends.
func saveDashFlags(t *testing.T) {
	t.Helper()
	oj, od, op, or := dashJSON, dashDays, dashPort, dashRefresh
	t.Cleanup(func() { dashJSON, dashDays, dashPort, dashRefresh = oj, od, op, or })
}

func TestApplyDashConfig(t *testing.T) {
	passed := func(names ...string) func(string) bool {
		return func(name string) bool { return slices.Contains(names, name) }
	}
	for _, tc := range []struct {
		name     string
		dc       config.DashConfig
		json     bool
		flags    func(string) bool
		wantPort int
		wantDays int
		wantErr  string
	}{
		{name: "unset", flags: noDashFlags, wantPort: 1111, wantDays: 2},
		{name: "config applies", dc: config.DashConfig{Port: 9000, Days: 30}, flags: noDashFlags, wantPort: 9000, wantDays: 30},
		{name: "flags win", dc: config.DashConfig{Port: 9000, Days: 30}, flags: passed("port", "days"), wantPort: 1111, wantDays: 2},
		{name: "flag hides bad config", dc: config.DashConfig{Port: 70000, Days: 999}, flags: passed("port", "days"), wantPort: 1111, wantDays: 2},
		{name: "boundaries", dc: config.DashConfig{Port: 65535, Days: 366, RefreshSeconds: 3600}, flags: noDashFlags, wantPort: 65535, wantDays: 366},
		{name: "low boundaries", dc: config.DashConfig{Port: 1, Days: 1, RefreshSeconds: 5}, flags: noDashFlags, wantPort: 1, wantDays: 1},
		{name: "port too big", dc: config.DashConfig{Port: 70000}, flags: noDashFlags, wantErr: "[dash] port"},
		{name: "port negative", dc: config.DashConfig{Port: -1}, flags: noDashFlags, wantErr: "[dash] port"},
		{name: "days too big", dc: config.DashConfig{Days: 999}, flags: noDashFlags, wantErr: "[dash] days"},
		{name: "days negative", dc: config.DashConfig{Days: -5}, flags: noDashFlags, wantErr: "[dash] days"},
		{name: "refresh too small", dc: config.DashConfig{RefreshSeconds: 4}, flags: noDashFlags, wantErr: "[dash] refresh_seconds"},
		{name: "refresh negative", dc: config.DashConfig{RefreshSeconds: -3}, flags: noDashFlags, wantErr: "[dash] refresh_seconds"},
		{name: "refresh too big", dc: config.DashConfig{RefreshSeconds: 3601}, flags: noDashFlags, wantErr: "[dash] refresh_seconds"},
		// --json never serves, so it ignores port and refresh_seconds.
		{name: "json ignores port and refresh", dc: config.DashConfig{Port: 70000, RefreshSeconds: 1, Days: 30}, json: true, flags: noDashFlags, wantPort: 1111, wantDays: 30},
		{name: "json still checks days", dc: config.DashConfig{Days: 999}, json: true, flags: noDashFlags, wantErr: "[dash] days"},
		{name: "people", dc: config.DashConfig{People: []config.DashPerson{{GitHub: "alice"}, {GitHub: "bob", Jira: "acct-bob"}}}, flags: noDashFlags, wantPort: 1111, wantDays: 2},
		{name: "person without login", dc: config.DashConfig{People: []config.DashPerson{{Name: "Alice"}}}, flags: noDashFlags, wantErr: "[[dash.people]] entry 1"},
		{name: "json checks people", dc: config.DashConfig{People: []config.DashPerson{{GitHub: "@alice"}}}, json: true, flags: noDashFlags, wantErr: "[[dash.people]] entry 1"},
		{name: "inventory ttl", dc: config.DashConfig{InventoryTTLSeconds: 60, TicketPrefixes: []string{"TEAM", "ops"}}, flags: noDashFlags, wantPort: 1111, wantDays: 2},
		{name: "inventory ttl max", dc: config.DashConfig{InventoryTTLSeconds: 86400}, json: true, flags: noDashFlags, wantPort: 1111, wantDays: 2},
		{name: "inventory ttl too small", dc: config.DashConfig{InventoryTTLSeconds: 59}, json: true, flags: noDashFlags, wantErr: "[dash] inventory_ttl_seconds"},
		{name: "inventory ttl too big", dc: config.DashConfig{InventoryTTLSeconds: 86401}, flags: noDashFlags, wantErr: "[dash] inventory_ttl_seconds"},
		{name: "inventory ttl negative", dc: config.DashConfig{InventoryTTLSeconds: -1}, flags: noDashFlags, wantErr: "[dash] inventory_ttl_seconds"},
		{name: "ticket prefix with digits", dc: config.DashConfig{TicketPrefixes: []string{"TEAM", "AB2"}}, flags: noDashFlags, wantErr: "[dash] ticket_prefixes"},
		{name: "ticket prefix with a dash", dc: config.DashConfig{TicketPrefixes: []string{"TEAM-123"}}, json: true, flags: noDashFlags, wantErr: "[dash] ticket_prefixes"},
		{name: "facts at their bounds", dc: config.DashConfig{Facts: config.DashFactsConfig{StaleDays: ptr(3650), SystemicRatio: ptr(1.0), SystemicMinPRs: ptr(2)}}, flags: noDashFlags, wantPort: 1111, wantDays: 2},
		{name: "stale_days zero", dc: config.DashConfig{Facts: config.DashFactsConfig{StaleDays: ptr(0)}}, json: true, flags: noDashFlags, wantErr: "[dash.facts] stale_days in ~/.wgo/config.toml must be between 1 and 3650 days, got 0"},
		{name: "systemic_ratio zero", dc: config.DashConfig{Facts: config.DashFactsConfig{SystemicRatio: ptr(0.0)}}, flags: noDashFlags, wantErr: "[dash.facts] systemic_ratio in ~/.wgo/config.toml must be greater than 0 and at most 1"},
		{name: "systemic_ratio as a percentage", dc: config.DashConfig{Facts: config.DashFactsConfig{SystemicRatio: ptr(60.0)}}, flags: noDashFlags, wantErr: "got 60"},
		{name: "systemic_min_prs one", dc: config.DashConfig{Facts: config.DashFactsConfig{SystemicMinPRs: ptr(1)}}, flags: noDashFlags, wantErr: "[dash.facts] systemic_min_prs in ~/.wgo/config.toml must be between 2 and 1000 PRs, got 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saveDashFlags(t)
			dashJSON, dashPort, dashDays = tc.json, 1111, 2
			err := applyDashConfig(tc.dc, tc.flags)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "; fix it") {
					t.Fatalf("want a %s error with a fix, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if dashPort != tc.wantPort || dashDays != tc.wantDays {
				t.Fatalf("port %d days %d, want %d and %d", dashPort, dashDays, tc.wantPort, tc.wantDays)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func TestDashFactThresholds(t *testing.T) {
	th, err := dashFactThresholds(config.DashFactsConfig{})
	if err != nil || !reflect.DeepEqual(th, dash.DefaultFactThresholds()) {
		t.Fatalf("unset: %+v, %v", th, err)
	}
	th, err = dashFactThresholds(config.DashFactsConfig{StaleDays: ptr(14), SystemicRatio: ptr(0.75)})
	if err != nil || !reflect.DeepEqual(th, dash.FactThresholds{StaleDays: 14, SystemicRatio: 0.75, SystemicMinPRs: dash.DefaultSystemicMinPRs}) {
		t.Fatalf("set: %+v, %v", th, err)
	}
}

func TestDashPeople(t *testing.T) {
	got := dashPeople([]config.DashPerson{{GitHub: "alice", Jira: "acct-alice", Name: "Alice"}, {GitHub: "bob"}})
	want := []dash.Person{{Login: "alice", Jira: "acct-alice", Name: "Alice"}, {Login: "bob"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if dashPeople(nil) != nil {
		t.Fatal("no entries means no configured people")
	}
}

func TestDashInventoryTTL(t *testing.T) {
	if got := dashInventoryTTL(config.DashConfig{}); got != dash.DefaultInventoryTTL || dash.ClosedInventoryTTL(got) != 30*time.Minute {
		t.Fatalf("default inventory TTL %v (closed %v), want 5m and 30m", got, dash.ClosedInventoryTTL(got))
	}
	if got := dashInventoryTTL(config.DashConfig{InventoryTTLSeconds: 120}); got != 2*time.Minute || dash.ClosedInventoryTTL(got) != 12*time.Minute {
		t.Fatalf("inventory TTL %v", got)
	}
}

func TestDashTicketPrefixes(t *testing.T) {
	cfg := &config.Config{Jira: config.JiraConfig{Project: "team", DefaultProject: "OPS",
		ProjectRules: []config.JiraProjectRule{{Repo: "acme/*", Project: "WEB"}, {Path: "x", Project: "TEAM"}, {Project: "AB2"}}}}
	if got, want := dashTicketPrefixes(cfg), []string{"TEAM", "OPS", "WEB"}; !slices.Equal(got, want) {
		t.Fatalf("[jira] prefixes %v, want %v", got, want)
	}
	cfg.Dash.TicketPrefixes = []string{"Core"}
	if got, want := dashTicketPrefixes(cfg), []string{"CORE"}; !slices.Equal(got, want) {
		t.Fatalf("[dash] ticket_prefixes %v, want %v (they replace [jira]'s)", got, want)
	}
	if got := dashTicketPrefixes(&config.Config{}); got != nil {
		t.Fatalf("no prefixes configured: %v", got)
	}
}

func TestGitHubUnavailable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("GITHUB_TOKEN", "")
	if got := githubUnavailable(); got != github.ErrNoAuth.Error() {
		t.Fatalf("no token and no gh: %q", got)
	}
	t.Setenv("GITHUB_TOKEN", "t")
	if got := githubUnavailable(); got != "" {
		t.Fatalf("with a token: %q", got)
	}
}

func TestDashInterval(t *testing.T) {
	for in, want := range map[int]time.Duration{0: dash.DefaultRefreshInterval, 5: 5 * time.Second, 60: time.Minute} {
		if got := dashInterval(config.DashConfig{RefreshSeconds: in}); got != want {
			t.Errorf("refresh_seconds %d: %v, want %v", in, got, want)
		}
	}
}

// TestRunDashChecksConfig verifies runDash applies [dash] config: a bad
// value stops it before anything is collected or served.
func TestRunDashChecksConfig(t *testing.T) {
	saveDashFlags(t)
	goldenHome(t, "[dash]\nport = 70000\n")
	dashJSON, dashDays, dashPort, dashRefresh = false, dash.DefaultDays, DefaultDashPort, false
	if err := runDash(context.Background(), &bytes.Buffer{}, noDashFlags); err == nil || !strings.Contains(err.Error(), "[dash] port") {
		t.Fatalf("want a [dash] port error, got %v", err)
	}
}

// TestDashCobraWiring runs wgo dash --json through cobra, so the real
// flag set decides which flags were passed: --days beats [dash] days,
// while [dash] days applies when --days is absent.
func TestDashCobraWiring(t *testing.T) {
	saveDashFlags(t)
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"flag wins", []string{"dash", "--json", "--days", "7"}, 7},
		{"config applies", []string{"dash", "--json"}, 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			goldenHome(t, "[discovery]\nbase_dirs = [\""+t.TempDir()+"\"]\n[dash]\ndays = 30\nport = 70000\n")
			t.Cleanup(func() {
				rootCmd.SetArgs(nil)
				rootCmd.SetOut(nil)
				for _, name := range []string{"json", "days"} {
					f := dashCmd.Flags().Lookup(name)
					_ = f.Value.Set(f.DefValue)
					f.Changed = false
				}
			})
			var buf bytes.Buffer
			rootCmd.SetOut(&buf)
			rootCmd.SetArgs(tc.args)
			if err := rootCmd.Execute(); err != nil {
				t.Fatalf("execute: %v\n%s", err, buf.String())
			}
			var out dashJSONOut
			if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
				t.Fatalf("decode: %v\n%s", err, buf.String())
			}
			if out.Snapshot.Days != tc.want {
				t.Fatalf("days %d, want %d", out.Snapshot.Days, tc.want)
			}
		})
	}
}

func TestDashLaunchConfigDegrades(t *testing.T) {
	var warn bytes.Buffer
	good := config.DashConfig{Terminal: "command", TerminalCommand: []string{"wezterm", "start", "--cwd", "{workspace}"}, Resume: "claude", Editor: "/usr/local/bin/zed"}
	if got := dashLaunchConfig("wgo dash", good, &warn); got.Terminal != "command" || got.Resume != "claude" || got.Editor != good.Editor || warn.Len() != 0 {
		t.Fatalf("good config: %+v %q", got, warn.String())
	}
	if got := dashLaunchConfig("wgo dash", config.DashConfig{Resume: "opencode"}, &warn); got.Resume != "opencode" || warn.Len() != 0 {
		t.Fatalf("OpenCode config: %+v %q", got, warn.String())
	}
	got := dashLaunchConfig("wgo dash", config.DashConfig{Terminal: "kitty", Resume: "bash -c evil", Editor: "zed"}, &warn)
	if got.Terminal != "" || got.TerminalCommand != nil || got.Resume != "" || got.Editor != "zed" {
		t.Fatalf("degraded = %+v", got)
	}
	for _, want := range []string{"ignoring [dash] resume", "ignoring [dash] terminal"} {
		if !strings.Contains(warn.String(), want) {
			t.Errorf("warnings lack %q: %s", want, warn.String())
		}
	}
	warn.Reset()
	got = dashLaunchConfig("wgo dash", config.DashConfig{Terminal: "command", TerminalCommand: []string{"wezterm", "--cwd={workspace}"}, Resume: "codex"}, &warn)
	if got.Terminal != "" || got.TerminalCommand != nil || got.Resume != "codex" || !strings.Contains(warn.String(), "whole argument") {
		t.Fatalf("partial = %+v %q", got, warn.String())
	}
	warn.Reset()
	got = dashLaunchConfig("wgo dash", config.DashConfig{Terminal: "ghostty", Resume: "codex"}, &warn)
	if got.Terminal != "" || got.TerminalCommand != nil || got.Resume != "codex" || !strings.Contains(warn.String(), "ignoring [dash] terminal") {
		t.Fatalf("removed macOS terminal = %+v %q", got, warn.String())
	}
}

// TestServeDashActionsNeedPageToken checks the wired server refuses an
// action without the page token and launches nothing.
func TestServeDashActionsNeedPageToken(t *testing.T) {
	ln, err := listenDash(0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	out := &syncBuffer{}
	done := make(chan error, 1)
	fl := &recordingLauncher{}
	go func() {
		done <- serveDash(ctx, out, ln, dashServer{
			source:   nilSource{},
			refresh:  func(context.Context) error { return nil },
			interval: time.Hour,
			errOut:   io.Discard,
			actions:  &dash.ActionOptions{Resolver: noResolver{}, Launcher: fl},
		})
	}()
	base := "http://" + ln.Addr().String()
	var resp *http.Response
	for i := 0; i < 100; i++ {
		req, _ := http.NewRequest(http.MethodPost, base+dash.ActionPath, strings.NewReader(`{"kind":"terminal","workspace_id":"ws-0000000000000000"}`))
		req.Header.Set("Origin", base)
		req.Header.Set("Content-Type", "application/json")
		if resp, err = http.DefaultClient.Do(req); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || fl.n.Load() != 0 {
		t.Fatalf("tokenless action: %d, %d launches", resp.StatusCode, fl.n.Load())
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "actions enabled for this page only") {
		t.Fatalf("banner: %q", out.String())
	}
}

type recordingLauncher struct{ n atomic.Int32 }

func (r *recordingLauncher) Launch(context.Context, launch.Action) launch.Result {
	r.n.Add(1)
	return launch.Result{}
}

type noResolver struct{}

func (noResolver) Resolve(string) (dash.Target, error) {
	return dash.Target{}, dash.ErrUnknownWorkspace
}

// TestDashPair covers [pair]'s teammate standing in for [[dash.people]]: a
// bare login is followed, anything else is left out with a warning that
// suggests the fix, and with [[dash.people]] set the teammate is not checked.
func TestDashPair(t *testing.T) {
	for _, tc := range []struct {
		name     string
		teammate string
		people   []config.DashPerson
		want     string
		warn     string
	}{
		{name: "none"},
		{name: "bare login", teammate: "carol", want: "carol"},
		{name: "at sign", teammate: "@carol", warn: `teammate = "carol"`},
		{name: "email", teammate: "carol@example.com", warn: `teammate = "carol"`},
		{name: "people configured", teammate: "@carol", people: []config.DashPerson{{GitHub: "bob"}}, want: "@carol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Pair: config.PairConfig{Teammate: tc.teammate, DisplayName: "Carol"}}
			cfg.Dash.People = tc.people
			var errOut bytes.Buffer
			got := dashPair(cfg, &errOut)
			if got.Login != tc.want {
				t.Errorf("login %q, want %q", got.Login, tc.want)
			}
			if tc.warn == "" && errOut.Len() > 0 {
				t.Errorf("unexpected warning: %s", errOut.String())
			}
			if tc.warn != "" && (!strings.Contains(errOut.String(), tc.warn) || !strings.Contains(errOut.String(), "[pair] teammate")) {
				t.Errorf("warning %q does not name [pair] teammate and suggest %s", errOut.String(), tc.warn)
			}
		})
	}
}

// TestDashRefreshTimeoutFlag: --refresh-timeout takes seconds or a
// duration, only with --refresh, and 0 or 1s to 1h.
func TestDashRefreshTimeoutFlag(t *testing.T) {
	oj, or, ot := dashJSON, dashRefresh, dashRefreshTimeout
	t.Cleanup(func() { dashJSON, dashRefresh, dashRefreshTimeout = oj, or, ot })

	var d time.Duration
	f := secondsFlag{&d}
	for in, want := range map[string]time.Duration{"90": 90 * time.Second, "2m": 2 * time.Minute, "0": 0, " 45s ": 45 * time.Second} {
		if err := f.Set(in); err != nil || d != want {
			t.Errorf("Set(%q) = %v, %v; want %v", in, d, err, want)
		}
	}
	if err := f.Set("soon"); err == nil || !strings.Contains(err.Error(), "seconds (90) or a duration (90s, 2m)") {
		t.Errorf("Set(soon) = %v", err)
	}
	if got := (secondsFlag{&ot}).String(); ot == DefaultDashRefreshTimeout && got != "60s" {
		t.Errorf("default shows as %q, want 60s", got)
	}

	changed := func(name string) bool { return name == "refresh-timeout" }
	dashJSON, dashRefresh, dashRefreshTimeout = true, false, 30*time.Second
	if err := runDash(context.Background(), &bytes.Buffer{}, changed); err == nil || !strings.Contains(err.Error(), "only applies with --refresh") ||
		!strings.Contains(err.Error(), "wgo dash --json --refresh --refresh-timeout 30s") {
		t.Fatalf("without --refresh: %v", err)
	}
	dashRefresh = true
	for _, bad := range []time.Duration{-time.Second, 500 * time.Millisecond, 2 * time.Hour} {
		dashRefreshTimeout = bad
		if err := runDash(context.Background(), &bytes.Buffer{}, changed); err == nil || !strings.Contains(err.Error(), "--refresh-timeout must be 0 (wait for every lookup) or between 1s and 1h") {
			t.Errorf("--refresh-timeout %v: %v", bad, err)
		}
	}
}
