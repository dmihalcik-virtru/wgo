package launch

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeRunner records every process it is asked to run and never runs one.
type fakeRunner struct {
	calls [][]string
	dirs  []string
	fail  map[string]bool // argv[0] (or "start:"+argv[0]) -> fail
	path  map[string]bool // executables LookPath finds
}

func (f *fakeRunner) Run(_ context.Context, dir string, argv []string) error {
	f.calls = append(f.calls, slices.Clone(argv))
	f.dirs = append(f.dirs, dir)
	if f.fail[argv[0]] {
		return errors.New(argv[0] + " failed")
	}
	return nil
}

func (f *fakeRunner) Start(dir string, argv []string) error {
	f.calls = append(f.calls, append([]string{"start:"}, argv...))
	f.dirs = append(f.dirs, dir)
	if f.fail["start:"+argv[0]] {
		return errors.New(argv[0] + " exited")
	}
	return nil
}

func (f *fakeRunner) LookPath(name string) (string, error) {
	if f.path[name] {
		return "/usr/local/bin/" + name, nil
	}
	return "", exec.ErrNotFound
}

const nasty = "/Users/me/work/it's a \"dir\" $(touch pwned) `x`\nline2"

func TestTerminalCommandArgvSubstitutesWholeElementsOnly(t *testing.T) {
	tmpl := []string{"wezterm", "start", "--cwd", "{workspace}", "--", "echo", "{workspace}x"}
	got := TerminalCommandArgv(tmpl, nasty)
	want := []string{"wezterm", "start", "--cwd", nasty, "--", "echo", "{workspace}x"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if tmpl[3] != "{workspace}" {
		t.Fatal("template was modified")
	}
}

func TestShellQuoteRoundTrip(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, s := range []string{"/tmp/plain", "/tmp/with space", nasty, "'", "''", "a'b'c", "-n", ""} {
		out, err := exec.Command(sh, "-c", "printf %s "+ShellQuote(s)).Output()
		if err != nil {
			t.Fatalf("sh -c printf %s: %v", ShellQuote(s), err)
		}
		if string(out) != s {
			t.Fatalf("round trip of %q gave %q", s, out)
		}
	}
	if got := CDCommand("/a b/it's"); got != `cd '/a b/it'\''s'` {
		t.Fatalf("CDCommand = %s", got)
	}
}

func TestResumeAllowlist(t *testing.T) {
	argv, err := ResumeArgv("claude")
	if err != nil || !slices.Equal(argv, []string{"claude", "--continue"}) {
		t.Fatalf("claude: %q %v", argv, err)
	}
	argv[0] = "mutated"
	if again, _ := ResumeArgv("claude"); again[0] != "claude" {
		t.Fatal("ResumeArgv returned the allowlist's own slice")
	}
	argv, err = ResumeArgv("opencode")
	if err != nil || !slices.Equal(argv, []string{"opencode", "--continue"}) {
		t.Fatalf("opencode: %q %v", argv, err)
	}
	for _, bad := range []string{"bash", "claude --dangerously-skip-permissions", "rm -rf /", "Claude", "/usr/bin/claude"} {
		if _, err := ResumeArgv(bad); err == nil {
			t.Errorf("ResumeArgv(%q) accepted", bad)
		}
		if err := (Config{Resume: bad}).Validate(); err == nil {
			t.Errorf("Validate accepted resume %q", bad)
		}
	}
	// A non-allowlisted resume launches nothing.
	f := &fakeRunner{}
	r := NewSystem(Config{Resume: "bash"}, f).Launch(context.Background(), Action{Kind: KindResume, Dir: "/w"})
	if r.Launched || len(f.calls) != 0 || !strings.Contains(r.Message, "not supported") {
		t.Fatalf("bad resume: %+v calls %q", r, f.calls)
	}
	r = NewSystem(Config{}, f).Launch(context.Background(), Action{Kind: KindResume, Dir: "/w"})
	if r.Launched || len(f.calls) != 0 || !strings.Contains(r.Message, "not configured") {
		t.Fatalf("unconfigured resume: %+v calls %q", r, f.calls)
	}
}

func TestCodexSessionResumeArgv(t *testing.T) {
	const id = "01932d84-3033-7448-8031-888888888888"
	for session, arg := range map[string]string{id: id, "": "--last"} {
		argv, err := ResumeSessionArgv("codex", session)
		if err != nil || !slices.Equal(argv, []string{"codex", "resume", arg}) {
			t.Errorf("session %q: %q %v", session, argv, err)
		}
	}
	for _, bad := range []string{"--last", "ses_abc", "codex-123", id[:35], id + ";echo", id + "\n"} {
		if _, err := ResumeSessionArgv("codex", bad); err == nil {
			t.Errorf("accepted %q as a Codex session ID", bad)
		}
	}

	f := &fakeRunner{}
	r := NewSystem(Config{Resume: "codex"}, f).Launch(context.Background(), Action{
		Kind: KindResume, Dir: nasty, SessionID: id,
	})
	if r.Launched || r.Copy != CDCommand(nasty)+" && codex resume "+id || len(f.calls) != 0 {
		t.Fatalf("selected session copy: %+v %q", r, f.calls)
	}
}

func TestOpenCodeSessionResumeArgv(t *testing.T) {
	argv, err := ResumeSessionArgv("opencode", "ses_dcd690ff8ffek1qGWY3IlIMgcY")
	if err != nil || !slices.Equal(argv, []string{"opencode", "-s", "ses_dcd690ff8ffek1qGWY3IlIMgcY"}) {
		t.Fatalf("selected OpenCode session: %q %v", argv, err)
	}
	for _, tc := range []struct{ tool, id string }{
		{"opencode", "ses_"}, {"opencode", "other_123"},
		{"opencode", "ses_a;touch /tmp/pwned"}, {"opencode", "ses_a b"},
		{"opencode", "ses_" + strings.Repeat("a", 125)}, {"claude", "ses_abc"},
	} {
		if _, err := ResumeSessionArgv(tc.tool, tc.id); err == nil {
			t.Errorf("accepted %q session %q", tc.tool, tc.id)
		}
	}

	cmd := []string{"wezterm", "start", "--cwd", "{workspace}"}
	f := &fakeRunner{}
	r := NewSystem(Config{Resume: "opencode", TerminalCommand: cmd}, f).Launch(context.Background(), Action{
		Kind: KindResume, Dir: nasty, SessionID: "ses_abc123",
	})
	if !r.Launched || r.Method != MethodTerminalCommand || r.Copy != "opencode -s ses_abc123" ||
		!slices.Equal(f.calls[0], []string{"start:", "wezterm", "start", "--cwd", nasty}) {
		t.Fatalf("selected session launch: %+v %q", r, f.calls)
	}
	f = &fakeRunner{}
	r = NewSystem(Config{Resume: "opencode"}, f).Launch(context.Background(), Action{
		Kind: KindResume, Dir: "/w x", SessionID: "ses_abc123",
	})
	if r.Launched || r.Copy != "cd '/w x' && opencode -s ses_abc123" || len(f.calls) != 0 {
		t.Fatalf("selected session copy: %+v %q", r, f.calls)
	}
	f = &fakeRunner{}
	r = NewSystem(Config{Resume: "opencode"}, f).Launch(context.Background(), Action{
		Kind: KindResume, Dir: "/w", SessionID: "ses_a;touch /tmp/pwned",
	})
	if r.Launched || len(f.calls) != 0 || !strings.Contains(r.Message, "expected an OpenCode ses_ ID") {
		t.Fatalf("invalid session launch: %+v %q", r, f.calls)
	}
}

func TestConfigValidate(t *testing.T) {
	good := []Config{
		{},
		{TerminalCommand: []string{"wezterm", "start", "--cwd", "{workspace}"}},
		{Terminal: "command", TerminalCommand: []string{"wezterm", "start", "--cwd", "{workspace}"}},
		{Resume: "codex"},
	}
	for _, c := range good {
		if err := c.Validate(); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	bad := []Config{
		{Terminal: "ghostty"},
		{Terminal: "iterm"},
		{Terminal: "terminal"},
		{Terminal: "xterm"},
		{Terminal: "command"},
		{TerminalCommand: []string{"wezterm", "--cwd={workspace}"}},
		{TerminalCommand: []string{""}},
	}
	for _, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("%+v accepted", c)
		}
	}
}

func TestTerminalFallbackOrder(t *testing.T) {
	ctx := context.Background()
	cmd := []string{"wezterm", "start", "--cwd", "{workspace}"}

	// Nothing configured: straight to the copyable cd command.
	f := &fakeRunner{}
	r := NewSystem(Config{}, f).Launch(ctx, Action{Kind: KindTerminal, Dir: "/w"})
	if r.Launched || r.Method != MethodCopy || r.Copy != "cd '/w'" || len(f.calls) != 0 {
		t.Fatalf("unconfigured: %+v %q", r, f.calls)
	}

	// terminal_command configured: runs detached with {workspace} substituted.
	f = &fakeRunner{}
	r = NewSystem(Config{TerminalCommand: cmd}, f).Launch(ctx, Action{Kind: KindTerminal, Dir: nasty})
	if !r.Launched || r.Method != MethodTerminalCommand || len(r.Fallbacks) != 0 {
		t.Fatalf("command launch: %+v", r)
	}
	if len(f.calls) != 1 || !slices.Equal(f.calls[0], []string{"start:", "wezterm", "start", "--cwd", nasty}) || f.dirs[0] != nasty {
		t.Fatalf("command argv: %q dirs %q", f.calls, f.dirs)
	}

	// terminal = "command" behaves the same way.
	f = &fakeRunner{}
	r = NewSystem(Config{Terminal: "command", TerminalCommand: cmd}, f).Launch(ctx, Action{Kind: KindTerminal, Dir: "/w"})
	if !r.Launched || r.Method != MethodTerminalCommand || len(f.calls) != 1 {
		t.Fatalf("explicit command: %+v %q", r, f.calls)
	}

	// terminal_command fails -> copyable cd with fallback reason.
	f = &fakeRunner{fail: map[string]bool{"start:wezterm": true}}
	r = NewSystem(Config{TerminalCommand: cmd}, f).Launch(ctx, Action{Kind: KindTerminal, Dir: nasty})
	if r.Launched || r.Method != MethodCopy || r.Copy != CDCommand(nasty) || len(r.Fallbacks) != 1 {
		t.Fatalf("copy fallback: %+v", r)
	}
}

func TestResumeProvidesCommandToPasteOrCopy(t *testing.T) {
	ctx := context.Background()
	cmd := []string{"wezterm", "start", "--cwd", "{workspace}"}

	// With terminal_command, opens the terminal and offers the resume command to paste.
	f := &fakeRunner{}
	r := NewSystem(Config{Resume: "claude", TerminalCommand: cmd}, f).Launch(ctx, Action{Kind: KindResume, Dir: nasty})
	if !r.Launched || r.Method != MethodTerminalCommand || r.Copy != "claude --continue" {
		t.Fatalf("resume via command: %+v", r)
	}
	if len(f.calls) != 1 || !slices.Equal(f.calls[0], []string{"start:", "wezterm", "start", "--cwd", nasty}) {
		t.Fatalf("resume argv: %q", f.calls)
	}

	// Without terminal_command, offers cd && resume to copy.
	f = &fakeRunner{}
	r = NewSystem(Config{Resume: "claude"}, f).Launch(ctx, Action{Kind: KindResume, Dir: "/w x"})
	if r.Launched || r.Copy != "cd '/w x' && claude --continue" || len(f.calls) != 0 {
		t.Fatalf("resume copy: %+v", r)
	}
}

func TestEditorArgv(t *testing.T) {
	cases := []struct {
		exe  string
		line int
		want []string
		ok   bool
	}{
		{"/usr/local/bin/code", 12, []string{"/usr/local/bin/code", "-g", nasty + ":12"}, true},
		{"/usr/bin/subl", 12, []string{"/usr/bin/subl", nasty}, false},
		{"/usr/local/bin/code", 0, []string{"/usr/local/bin/code", nasty}, false},
	}
	for _, c := range cases {
		got, ok := EditorArgv(c.exe, nasty, c.line)
		if !slices.Equal(got, c.want) || ok != c.ok {
			t.Errorf("EditorArgv(%s, %d) = %q %v", c.exe, c.line, got, ok)
		}
	}
}

func TestEditorFallbackOrder(t *testing.T) {
	ctx := context.Background()
	// Configured editor wins.
	f := &fakeRunner{path: map[string]bool{"subl": true, "code": true}}
	r := NewSystem(Config{Editor: "subl"}, f).Launch(ctx, Action{Kind: KindFile, File: "/p/plan.md", Line: 7})
	if r.Method != MethodEditor || !slices.Equal(f.calls[0], []string{"/usr/local/bin/subl", "/p/plan.md"}) || !strings.Contains(r.Message, "line 7") {
		t.Fatalf("configured: %+v %q", r, f.calls)
	}
	// Configured editor fails -> falls back to code with -g.
	f = &fakeRunner{path: map[string]bool{"subl": true, "code": true}, fail: map[string]bool{"/usr/local/bin/subl": true}}
	r = NewSystem(Config{Editor: "subl"}, f).Launch(ctx, Action{Kind: KindFile, File: "/p/plan.md", Line: 7})
	if r.Method != MethodCode || !slices.Equal(f.calls[1], []string{"/usr/local/bin/code", "-g", "/p/plan.md:7"}) || len(r.Fallbacks) != 1 {
		t.Fatalf("code fallback: %+v %q", r, f.calls)
	}
	// No editor available -> copy the path.
	f = &fakeRunner{}
	r = NewSystem(Config{}, f).Launch(ctx, Action{Kind: KindEditor, Dir: "/w"})
	if r.Launched || r.Method != MethodCopy || r.Copy != "/w" || len(f.calls) != 0 || len(r.Fallbacks) != 1 {
		t.Fatalf("no editor: %+v %q", r, f.calls)
	}
}

func TestExecRunnerUsesArgvNotShell(t *testing.T) {
	// Run a harmless real process: the "$(...)" argument must arrive
	// verbatim, which it would not through a shell.
	if _, err := exec.LookPath("true"); err != nil {
		t.Skip("no true")
	}
	if err := (ExecRunner{}).Run(context.Background(), t.TempDir(), []string{"true", "$(exit 1)"}); err != nil {
		t.Fatal(err)
	}
	if err := (ExecRunner{}).Run(context.Background(), "", []string{"false"}); err == nil {
		t.Fatal("false succeeded")
	}
	if err := (ExecRunner{}).Start("", []string{"false"}); err == nil {
		t.Fatal("Start(false) should report the fast failure")
	}
	if err := (ExecRunner{}).Start("", []string{"wgo-no-such-terminal-xyz"}); err == nil {
		t.Fatal("Start of a missing binary succeeded")
	}
}

func TestExecRunnerLogsLateFailure(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	old := startGrace
	startGrace = 50 * time.Millisecond
	t.Cleanup(func() { startGrace = old })
	logged := make(chan string, 1)
	r := ExecRunner{Logf: func(format string, args ...any) { logged <- fmt.Sprintf(format, args...) }}
	// Outlives the grace, then fails: reported as opened, then logged.
	if err := r.Start("", []string{"sh", "-c", "echo starting >&2; sleep 0.3; echo boom >&2; exit 3"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case msg := <-logged:
		if !strings.Contains(msg, "sh exited after it was reported as opened") || !strings.Contains(msg, "exit status 3") || !strings.Contains(msg, "boom") {
			t.Fatalf("log = %q", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("late failure was not logged")
	}
	// A late success logs nothing.
	if err := r.Start("", []string{"sh", "-c", "sleep 0.2"}); err != nil {
		t.Fatal(err)
	}
	select {
	case msg := <-logged:
		t.Fatalf("success logged %q", msg)
	case <-time.After(600 * time.Millisecond):
	}
}

func TestExecRunnerStderrIsNotAPipe(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	// A pipe's reader lives in wgo, so a terminal that outlives wgo would
	// lose its stderr; the child must get a file instead.
	probe := []string{"sh", "-c", "if [ -p /dev/fd/2 ]; then echo stderr-is-a-pipe >&2; exit 3; fi"}
	if err := (ExecRunner{}).Start("", probe); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := (ExecRunner{}).Run(context.Background(), "", probe); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestExecRunnerReportsStderr(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	fail := []string{"sh", "-c", "echo first >&2; echo second >&2; exit 4"}
	if err := (ExecRunner{}).Run(context.Background(), "", fail); err == nil || !strings.Contains(err.Error(), "exit status 4: first") {
		t.Fatalf("Run err = %v", err)
	}
	if err := (ExecRunner{}).Start("", fail); err == nil || !strings.Contains(err.Error(), "exit status 4: first") {
		t.Fatalf("Start err = %v", err)
	}
}

func TestExecRunnerRunDoesNotWaitForForkedChild(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	// An editor that forks a GUI child and exits must not hold the request
	// open until the child exits.
	start := time.Now()
	if err := (ExecRunner{}).Run(context.Background(), "", []string{"sh", "-c", "sleep 5 & exit 0"}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Run waited %v for a forked child", d)
	}
}

func TestLaunchRefusesRelativeOrUncleanPaths(t *testing.T) {
	ctx := context.Background()
	for _, a := range []Action{
		{Kind: KindTerminal, Dir: "-e"},
		{Kind: KindTerminal, Dir: "relative/dir"},
		{Kind: KindEditor, Dir: ""},
		{Kind: KindEditor, Dir: "/w/../etc"},
		{Kind: KindFile, Dir: "/w", File: "--goto"},
		{Kind: KindFile, Dir: "/w", File: "/w/spec/"},
	} {
		f := &fakeRunner{}
		r := NewSystem(Config{Resume: "claude"}, f).Launch(ctx, a)
		if r.Launched || r.Method != MethodCopy || len(f.calls) != 0 {
			t.Errorf("%+v: launched %+v, calls %v", a, r, f.calls)
		}
	}
}
