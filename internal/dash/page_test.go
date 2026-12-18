package dash

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/review"
)

func get(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

var bootRe = regexp.MustCompile(`<script id="wgo-boot" type="application/json">(.*?)</script>`)

func bootOf(t *testing.T, body string) map[string]any {
	t.Helper()
	m := bootRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no bootstrap element in page")
	}
	var boot map[string]any
	if err := json.Unmarshal([]byte(m[1]), &boot); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	return boot
}

// checkCSP asserts the policy allows exactly the page's inline scripts and
// styles and nothing that would let injected markup run.
func checkCSP(t *testing.T, csp, body string) {
	t.Helper()
	for _, bad := range []string{"unsafe-inline", "unsafe-eval", "*", "http:", "https:"} {
		if strings.Contains(csp, bad) {
			t.Errorf("CSP contains %q: %s", bad, csp)
		}
	}
	// Exact directive set: a new or loosened directive fails. Script and
	// style sources must be sha256 hashes only (or 'none').
	fixed := map[string]string{
		"default-src":     "'none'",
		"connect-src":     "'self'",
		"img-src":         "'self' data:",
		"base-uri":        "'none'",
		"form-action":     "'none'",
		"frame-ancestors": "'none'",
	}
	got := map[string]string{}
	for _, d := range strings.Split(csp, ";") {
		name, val, _ := strings.Cut(strings.TrimSpace(d), " ")
		if _, dup := got[name]; dup {
			t.Errorf("CSP repeats directive %q: %s", name, csp)
		}
		got[name] = val
	}
	if len(got) != len(fixed)+2 {
		t.Errorf("CSP directives = %v, want exactly %d", got, len(fixed)+2)
	}
	for name, want := range fixed {
		if got[name] != want {
			t.Errorf("CSP %s = %q, want %q: %s", name, got[name], want, csp)
		}
	}
	for _, name := range []string{"script-src", "style-src"} {
		for _, src := range strings.Fields(got[name]) {
			if !(strings.HasPrefix(src, "'sha256-") && strings.HasSuffix(src, "'")) {
				t.Errorf("CSP %s has non-hash source %q: %s", name, src, csp)
			}
		}
		if got[name] == "" {
			t.Errorf("CSP lacks %s: %s", name, csp)
		}
	}
	n := 0
	for _, re := range []*regexp.Regexp{inlineScript, inlineStyle} {
		for _, m := range re.FindAllStringSubmatch(body, -1) {
			sum := sha256.Sum256([]byte(m[1]))
			if h := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"; !strings.Contains(csp, h) {
				t.Errorf("CSP lacks the hash of an inline element (%.40q)", m[1])
			}
			n++
		}
	}
	if n < 3 {
		t.Errorf("found only %d inline scripts/styles", n)
	}
	if strings.Count(csp, "'sha256-") != n {
		t.Errorf("CSP has %d hashes for %d inline elements", strings.Count(csp, "'sha256-"), n)
	}
	// Executable scripts carry no attributes, so every hashed element is
	// accounted for; any other <script ...> must be inert JSON.
	for _, m := range regexp.MustCompile(`<script[^>]+>`).FindAllString(body, -1) {
		if !strings.Contains(m, `type="application/json"`) {
			t.Errorf("unexpected script element %s", m)
		}
	}
}

func TestLivePageServesExplorerWithBootAndCSP(t *testing.T) {
	srv := newServer(t, fixtureDash(t))
	resp, body := get(t, srv.URL+"/")
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("page: %d %v", resp.StatusCode, resp.Header)
	}
	for _, want := range []string{"<title>wgo dash — live work</title>", "<h1>wgo dash</h1>", `<div id="app">`, "window.WGOLive", "window.d3force", "/api/snapshot"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// The bootstrap precedes the app so the app can read it as it starts.
	if strings.Index(body, `id="wgo-boot"`) > strings.Index(body, "window.WGOLive") {
		t.Error("bootstrap comes after the live app")
	}
	boot := bootOf(t, body)
	if boot["mode"] != "live" || boot["api"] != "/api/snapshot" || boot["poll_ms"] != float64(5000) || boot["focus"] != nil {
		t.Errorf("boot = %v", boot)
	}
	checkCSP(t, resp.Header.Get("Content-Security-Policy"), body)

	resp, _ = get(t, srv.URL+"/nope")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("/nope: %d", resp.StatusCode)
	}
}

func TestLivePageRendersBeforeAnySnapshot(t *testing.T) {
	srv := newServer(t, emptySource{})
	resp, body := get(t, srv.URL+"/")
	if resp.StatusCode != 200 || !strings.Contains(body, "Loading the snapshot") {
		t.Fatalf("page before snapshot: %d", resp.StatusCode)
	}
}

// liveAppSource is live.js as inlined into the live page, without the other
// assets (style, d3-force) that would make a substring search meaningless.
func liveAppSource(t *testing.T) string {
	t.Helper()
	live, err := review.RenderPage(review.Page{Mode: review.ModeLive, Boot: liveBoot{Mode: "live"}})
	if err != nil {
		t.Fatal(err)
	}
	page := string(live)
	i := strings.Index(page, "/* wgo dash live explorer")
	if i < 0 {
		t.Fatal("live page has no live.js header comment")
	}
	j := strings.Index(page[i:], "</script>")
	if j < 0 {
		t.Fatal("live.js is not closed by </script>")
	}
	return page[i : i+j]
}

// hasJSONPath reports whether the JSON field path names a field of ty,
// following pointers, slices and nested structs.
func hasJSONPath(ty reflect.Type, path []string) bool {
	for ty.Kind() == reflect.Pointer || ty.Kind() == reflect.Slice {
		ty = ty.Elem()
	}
	if len(path) == 0 {
		return true
	}
	if ty.Kind() != reflect.Struct {
		return false
	}
	for f := range ty.Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name == path[0] {
			return hasJSONPath(f.Type, path[1:])
		}
	}
	return false
}

// setInJSON reports whether some value in vs has the field path set,
// looking into every element of a list on the way.
func setInJSON(vs []any, path []string) bool {
	if len(path) == 0 {
		return len(vs) > 0
	}
	var next []any
	for _, v := range vs {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		switch c := m[path[0]].(type) {
		case nil:
		case []any:
			if len(path) == 1 {
				next = append(next, c)
			} else {
				next = append(next, c...)
			}
		default:
			next = append(next, c)
		}
	}
	return setInJSON(next, path[1:])
}

// TestLiveAppKeepsTheTokenInAHeader: the only POSTs are the token-guarded
// actions and Mark seen; the token goes in a header, never a URL, storage, a
// beacon or a log, and live.js writes no markup from strings.
func TestLiveAppKeepsTheTokenInAHeader(t *testing.T) {
	app := liveAppSource(t)
	for _, bad := range []string{`XMLHttpRequest`, `sendBeacon`, `localStorage`, `sessionStorage`, `document\.cookie`, `token=`, `\?token`, `console\.log`,
		`\beval\(`, `new Function`, `\.innerHTML`, `\.outerHTML`, `insertAdjacentHTML`, `document\.write`, `\.submit\(`, `Access-Control`} {
		if loc := regexp.MustCompile(bad).FindStringIndex(app); loc != nil {
			t.Errorf("live app matches %s: %q", bad, app[max(0, loc[0]-40):min(len(app), loc[1]+40)])
		}
	}
	if n := strings.Count(app, `method: "POST"`); n != 1 {
		t.Errorf("want exactly one POST (postJSON), found %d", n)
	}
	if !strings.Contains(app, `"X-Wgo-Token": BOOT.token`) {
		t.Error("postJSON does not send the token header")
	}
	if strings.Count(app, "BOOT.token") != strings.Count(app, "!BOOT.token")+strings.Count(app, `"X-Wgo-Token": BOOT.token`) {
		t.Error("BOOT.token is used somewhere other than the header and enablement checks")
	}
}

// TestLiveAddonsFollowTheLiveAppRules holds every live-*.js addon (gh-101
// to gh-105 add them) to live.js's rules: no markup from strings, no eval,
// no storage or beacons, no POST and no token; and it must register through
// WGOLive rather than reach into the page. Each live-*.css is an addon's
// stylesheet: listed with it, loading nothing and staying a stylesheet.
func TestLiveAddonsFollowTheLiveAppRules(t *testing.T) {
	addons, err := filepath.Glob(filepath.Join("..", "review", "web", "live-*.js"))
	if err != nil {
		t.Fatal(err)
	}
	scripts, styles := liveAddonFiles(liveAddons)
	for _, path := range addons {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, bad := range []string{`XMLHttpRequest`, `sendBeacon`, `localStorage`, `sessionStorage`, `document\.cookie`, `console\.log`,
			`\beval\(`, `new Function`, `\.innerHTML`, `\.outerHTML`, `insertAdjacentHTML`, `document\.write`, `\.submit\(`, `"POST"`, `BOOT\.token`, `X-Wgo-Token`,
			`wgo-boot`, `__wgoStore`, `action_api`, `ack_api`} {
			if regexp.MustCompile(bad).MatchString(src) {
				t.Errorf("%s matches %s", path, bad)
			}
		}
		if !strings.Contains(src, "WGOLive.register") {
			t.Errorf("%s does not register through WGOLive.registerView/registerPanel", path)
		}
		if !slices.Contains(scripts, "web/"+filepath.Base(path)) {
			t.Errorf("%s is not listed in liveAddons, so the page never inlines it", path)
		}
	}
	sheets, err := filepath.Glob(filepath.Join("..", "review", "web", "live-*.css"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range sheets {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		// No imports, fonts or images from anywhere (the policy would refuse
		// most, but an addon should not try), no legacy script hooks, and
		// nothing that would close the page's <style> element.
		for _, bad := range []string{`(?i)@import`, `(?i)url\(`, `(?i)@font-face`, `(?i)expression\(`, `(?i)behavior\s*:`, `(?i)-moz-binding`, `(?i)</style`, `(?i)<script`} {
			if regexp.MustCompile(bad).Match(b) {
				t.Errorf("%s matches %s", path, bad)
			}
		}
		if !slices.Contains(styles, "web/"+filepath.Base(path)) {
			t.Errorf("%s is not listed as an addon's Style in liveAddons, so the page never inlines it", path)
		}
	}
	for _, a := range liveAddons {
		name := strings.TrimSuffix(strings.TrimPrefix(a.Script, "web/live-"), ".js")
		if !strings.HasPrefix(a.Script, "web/live-") || !strings.HasSuffix(a.Script, ".js") || name == "" {
			t.Errorf("addon %s: live page addon scripts are web/live-<name>.js", a.Script)
		}
		if a.Style != "" && a.Style != "web/live-"+name+".css" {
			t.Errorf("addon %s: its stylesheet is web/live-%s.css, not %s", a.Script, name, a.Style)
		}
	}
	// Views and panels get ctx.boot without the action token (L.addonBoot),
	// never the page's own bootstrap.
	app := liveAppSource(t)
	if regexp.MustCompile(`boot:\s*BOOT\b`).MatchString(app) || !strings.Contains(app, "boot: ADDON_BOOT") {
		t.Error("live.js must hand addons ADDON_BOOT (L.addonBoot), not BOOT")
	}
}

// TestLiveDataContract pins the /api/snapshot fields the live page reads.
// If a field is renamed in the model, the page would silently show it as
// missing; this fails instead.
func TestLiveDataContract(t *testing.T) {
	srv := newServer(t, fixtureDash(t))
	resp, body := get(t, srv.URL+"/api/snapshot")
	if resp.StatusCode != 200 {
		t.Fatalf("%d", resp.StatusCode)
	}
	var p map[string]any
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"status", "generation", "age_seconds", "loaded_from_disk", "snapshot", "delta"} {
		if _, ok := p[k]; !ok {
			t.Errorf("payload lacks %q", k)
		}
	}
	if p["status"] != "ready" {
		t.Errorf("status = %v", p["status"])
	}
	snap := p["snapshot"].(map[string]any)
	for _, k := range []string{"nodes", "edges", "counts", "sources", "diagnostics"} {
		if _, ok := snap[k]; !ok {
			t.Errorf("snapshot lacks %q", k)
		}
	}
	counts := snap["counts"].(map[string]any)
	for _, k := range []string{"days", "activity", "pr_states", "agents"} {
		if _, ok := counts[k]; !ok {
			t.Errorf("counts lacks %q", k)
		}
	}
	if d := p["delta"].(map[string]any); d["status"] != "no_previous_look" {
		t.Errorf("delta = %v", d)
	}

	// Every per-kind field the page reads must be a JSON field of the model,
	// be read by live.js itself, and be set somewhere in the fixture, so a
	// rename on either side fails here instead of showing as "missing".
	// Nested fields are dotted paths; a path through a list means any element.
	fields := map[string][]string{
		"effort":    {"group", "description", "source", "conflicts", "conflicts.workspace_id", "conflicts.claimed_by"},
		"workspace": {"bookmark", "stack", "stack.position", "stack.size", "stack.bookmarks", "description", "last_activity", "annotation", "error", "is_main", "repo_slug", "path", "change_id", "changes"},
		"bookmark":  {"pr_lookup", "pr_count", "pr_fetched_at"},
		"pr":        {"state", "is_draft", "checks", "review_decision", "requested_reviewers", "reviewers_known", "freshness", "url", "title", "updated_at"},
		"ticket":    {"status", "freshness", "url", "title", "system"},
		"agent":     {"tool", "status", "liveness", "branch", "start_time", "last_activity", "conflict", "conflicts_with", "session_id"},
	}
	models := map[string]reflect.Type{
		"effort": reflect.TypeFor[EffortInfo](), "workspace": reflect.TypeFor[WorkspaceInfo](), "bookmark": reflect.TypeFor[BookmarkInfo](),
		"pr": reflect.TypeFor[PRInfo](), "ticket": reflect.TypeFor[TicketInfo](), "agent": reflect.TypeFor[AgentInfo](),
	}
	app := liveAppSource(t)
	for kind, paths := range fields {
		var infos []any
		for _, n := range snap["nodes"].([]any) {
			if node := n.(map[string]any); node["kind"] == kind && node[kind] != nil {
				infos = append(infos, node[kind])
			}
		}
		for _, path := range paths {
			if !hasJSONPath(models[kind], strings.Split(path, ".")) {
				t.Errorf("%s.%s: the page reads it, but %s has no such JSON field", kind, path, models[kind].Name())
			}
			leaf := path[strings.LastIndex(path, ".")+1:]
			if !regexp.MustCompile(`\.` + leaf + `\b|"` + leaf + `"`).MatchString(app) {
				t.Errorf("%s.%s: live.js never reads it", kind, path)
			}
			if !setInJSON(infos, strings.Split(path, ".")) {
				t.Errorf("%s.%s: no %s node in the fixture sets it", kind, path, kind)
			}
		}
	}
	// The fixture exercises the states the page must label distinctly.
	for _, want := range []string{`"pr_lookup":"unknown"`, `"pr_lookup":"stale"`, `"liveness":"uncertain"`, `"conflict":true`, `"group":"ungrouped"`, `"freshness":"unknown"`} {
		if !strings.Contains(body, want) {
			t.Errorf("fixture snapshot lacks %s", want)
		}
	}
}

func TestLiveFixtureAgeAdvances(t *testing.T) {
	d := fixtureDash(t)
	v := d.Current()
	var a, b strings.Builder
	_ = v.WriteJSON(&a, time.Now())
	_ = v.WriteJSON(&b, time.Now().Add(10*time.Second))
	if a.String() == b.String() {
		t.Error("age_seconds does not advance between reads")
	}
}

func TestLivePageRenderFailureIsLogged(t *testing.T) {
	var logged []string
	s := &server{
		opts: HandlerOptions{Logf: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }},
		err:  errors.New("bootstrap marker missing"),
	}
	rec := httptest.NewRecorder()
	s.serveLive(rec, liveBoot{}, http.StatusOK)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "bootstrap marker missing") {
		t.Fatalf("logged %q, want the render error", logged)
	}
}
