// Package launch opens local tools at a workspace: a configured terminal
// command, an agent resume, or an editor.
//
// It is the shared launcher behind `wgo dash` browser actions (gh-70) and is
// meant to be reused by #27's launch affordances. Callers hand it a validated
// absolute path; it never starts a shell. Every process is started with an
// explicit argv through os/exec. When no launcher is configured or the
// preferred method fails, it returns a shell-quoted `cd` / resume command or
// path for the user to copy, reporting which method was used and why earlier
// ones failed. A launch never changes jj, plan or agent state.
package launch

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Kind is what to open.
type Kind string

// Action kinds.
const (
	// KindTerminal opens a terminal whose working directory is Dir.
	KindTerminal Kind = "terminal"
	// KindResume opens a terminal in Dir and returns the allowlisted
	// agent resume command to run there.
	KindResume Kind = "resume"
	// KindEditor opens Dir in an editor.
	KindEditor Kind = "editor"
	// KindFile opens File in an editor, at Line when the editor supports it.
	KindFile Kind = "file"
)

// Action is one launch request. Paths are absolute, already validated by the
// caller; nothing in an Action comes from a browser or a URL.
type Action struct {
	Kind Kind
	// Dir is the workspace directory (terminal, resume, editor).
	Dir string
	// SessionID selects a specific Codex or OpenCode conversation for KindResume.
	// Empty uses the configured tool's workspace-level resume command.
	SessionID string
	// File is the file to open (KindFile), and Line its 1-based line, or 0.
	File string
	Line int
}

// Methods reported in Result.Method and Result.Fallbacks.
const (
	MethodTerminalCommand = "terminal_command"
	MethodEditor          = "editor" // the configured dash.editor
	MethodCode            = "code"
	MethodCopy            = "copy" // nothing launched: Copy holds what to run or open
)

// Result reports what a launch did.
type Result struct {
	// Launched is true when a process was started successfully; false when
	// the result is only something to copy.
	Launched bool `json:"launched"`
	// Method is the method that succeeded, or MethodCopy.
	Method string `json:"method"`
	// Message is a human-readable account of what happened.
	Message string `json:"message"`
	// Copy is text the user can copy and run or open: a shell-quoted cd
	// command, resume command, or path. It is set whenever the action could
	// not be fully carried out (including resume, where the user pastes the
	// command into the opened terminal).
	Copy string `json:"copy,omitempty"`
	// Fallbacks lists the methods tried before Method, each with why it
	// failed, in the order they were tried.
	Fallbacks []string `json:"fallbacks,omitempty"`
}

// Launcher opens tools for actions. System is the real implementation;
// tests inject fakes.
type Launcher interface {
	Launch(ctx context.Context, a Action) Result
}

// Terminal choices for Config.Terminal.
const (
	TerminalCommand = "command"
)

// WorkspacePlaceholder is replaced by the workspace directory in
// Config.TerminalCommand. Only an argv element that is exactly the
// placeholder is replaced.
const WorkspacePlaceholder = "{workspace}"

// resumeTools is the fixed allowlist of agent tools Resume can start, and
// the argv each one runs. Only trusted local config selects among them.
var resumeTools = map[string][]string{
	"claude":   {"claude", "--continue"},
	"codex":    {"codex", "resume", "--last"},
	"opencode": {"opencode", "--continue"},
}

var openCodeSessionID = regexp.MustCompile(`^ses_[A-Za-z0-9]+$`)
var codexSessionID = regexp.MustCompile(`(?i)^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// ResumeTools lists the allowlisted resume tool names, sorted.
func ResumeTools() []string {
	out := make([]string, 0, len(resumeTools))
	for k := range resumeTools {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ResumeArgv returns the argv for an allowlisted resume tool, or an error
// naming the allowed tools.
func ResumeArgv(tool string) ([]string, error) {
	argv, ok := resumeTools[tool]
	if !ok {
		return nil, fmt.Errorf("resume tool %q is not supported; set dash.resume to one of %s, or leave it empty to hide Resume", tool, strings.Join(ResumeTools(), ", "))
	}
	return slices.Clone(argv), nil
}

// ResumeSessionArgv validates a selected session against the tool's ID format
// before it reaches a copyable command. Empty selects workspace resume.
func ResumeSessionArgv(tool, sessionID string) ([]string, error) {
	if sessionID == "" {
		return ResumeArgv(tool)
	}
	if tool == "codex" {
		if !codexSessionID.MatchString(sessionID) {
			return nil, fmt.Errorf("cannot resume session %q with %q: expected a Codex session UUID", sessionID, tool)
		}
		return []string{"codex", "resume", sessionID}, nil
	}
	if tool != "opencode" || len(sessionID) > 128 || !openCodeSessionID.MatchString(sessionID) {
		return nil, fmt.Errorf("cannot resume session %q with %q: expected an OpenCode ses_ ID", sessionID, tool)
	}
	return []string{"opencode", "-s", sessionID}, nil
}

// Config is the trusted local launch configuration (the [dash] section).
type Config struct {
	// Terminal is empty (use TerminalCommand if set, else copy) or "command".
	Terminal string
	// TerminalCommand is the argv for launching a terminal.
	// WorkspacePlaceholder elements are replaced by the workspace directory.
	TerminalCommand []string
	// Resume is an allowlisted tool name, or empty to disable Resume.
	Resume string
	// Editor is an editor executable to prefer over code.
	Editor string
}

// Validate reports every problem with c. A zero Config is valid.
func (c Config) Validate() error {
	var errs []error
	switch c.Terminal {
	case "":
	case TerminalCommand:
		if len(c.TerminalCommand) == 0 {
			errs = append(errs, errors.New(`dash.terminal = "command" needs dash.terminal_command, e.g. ["wezterm", "start", "--cwd", "{workspace}"]`))
		}
	default:
		errs = append(errs, fmt.Errorf(`dash.terminal = %q is not supported; use "command" (with dash.terminal_command) or leave it unset`, c.Terminal))
	}
	for i, a := range c.TerminalCommand {
		if a != WorkspacePlaceholder && strings.Contains(a, WorkspacePlaceholder) {
			errs = append(errs, fmt.Errorf("dash.terminal_command[%d] = %q: %s is only replaced as a whole argument; split it into its own element", i, a, WorkspacePlaceholder))
		}
	}
	if len(c.TerminalCommand) > 0 && strings.TrimSpace(c.TerminalCommand[0]) == "" {
		errs = append(errs, errors.New("dash.terminal_command: the first element must name the terminal executable"))
	}
	if c.Resume != "" {
		if _, err := ResumeArgv(c.Resume); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ShellQuote quotes s for a POSIX shell: it wraps s in single quotes and
// writes each embedded single quote as quote, backslash, quote, quote
// (close, escaped quote, reopen). Any byte, including a newline, is literal
// inside the quotes.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// CDCommand is the copyable command that changes to dir.
func CDCommand(dir string) string { return "cd " + ShellQuote(dir) }

// TerminalCommandArgv substitutes dir for every element of tmpl that is
// exactly WorkspacePlaceholder. Nothing else is changed or split.
func TerminalCommandArgv(tmpl []string, dir string) []string {
	out := make([]string, len(tmpl))
	for i, a := range tmpl {
		if a == WorkspacePlaceholder {
			a = dir
		}
		out[i] = a
	}
	return out
}

// editorFlavor is how an editor takes a line number.
type editorFlavor int

const (
	flavorPlain  editorFlavor = iota // editor <path>
	flavorVSCode                     // code -g <file>:<line>
)

func flavorOf(exe string) editorFlavor {
	switch strings.TrimSuffix(strings.ToLower(filepath.Base(exe)), ".exe") {
	case "code", "code-insiders", "cursor", "windsurf", "codium", "vscodium", "antigravity", "agy":
		return flavorVSCode
	}
	return flavorPlain
}

// EditorArgv opens path (a file or directory) in exe, at line when line > 0
// and the editor supports it. lineOK reports whether the line was passed.
func EditorArgv(exe, path string, line int) (argv []string, lineOK bool) {
	if line > 0 && flavorOf(exe) == flavorVSCode {
		return []string{exe, "-g", path + ":" + strconv.Itoa(line)}, true
	}
	return []string{exe, path}, false
}

// Runner runs processes. The real one uses os/exec; tests inject a fake.
type Runner interface {
	// Run runs argv in dir (when set) and waits for it to exit.
	Run(ctx context.Context, dir string, argv []string) error
	// Start starts argv in dir detached from wgo and returns once it is
	// clearly running or has failed.
	Start(dir string, argv []string) error
	// LookPath finds an executable on PATH.
	LookPath(name string) (string, error)
}

// System is the real Launcher.
type System struct {
	cfg Config
	run Runner
}

// NewSystem returns a Launcher for cfg using r (ExecRunner when nil).
func NewSystem(cfg Config, r Runner) *System {
	if r == nil {
		r = ExecRunner{}
	}
	return &System{cfg: cfg, run: r}
}

// Launch implements Launcher.
func (s *System) Launch(ctx context.Context, a Action) Result {
	p := a.Dir
	if a.Kind == KindFile {
		p = a.File
	}
	// Callers resolve and contain paths before this point; checking again
	// here keeps a relative path, or one starting with "-", from ever
	// reaching an argv where it could be read as a flag.
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return Result{Method: MethodCopy, Message: fmt.Sprintf("refusing to launch for %q: not a clean absolute path", p)}
	}
	switch a.Kind {
	case KindTerminal:
		return s.terminal(a.Dir, nil)
	case KindResume:
		argv, err := ResumeSessionArgv(s.cfg.Resume, a.SessionID)
		if s.cfg.Resume == "" {
			err = errors.New("resume is not configured; set dash.resume = \"claude\" in ~/.wgo/config.toml")
		}
		if err != nil {
			return Result{Method: MethodCopy, Message: err.Error()}
		}
		return s.terminal(a.Dir, argv)
	case KindEditor:
		return s.editor(ctx, a.Dir, 0)
	case KindFile:
		return s.editor(ctx, a.File, a.Line)
	}
	return Result{Method: MethodCopy, Message: fmt.Sprintf("unknown launch kind %q", a.Kind)}
}

type attempt struct {
	method string
	try    func() error
}

// first runs attempts in order and returns the first that succeeds, with
// the failures before it.
func first(attempts []attempt) (method string, fallbacks []string, ok bool) {
	for _, at := range attempts {
		err := at.try()
		if err == nil {
			return at.method, fallbacks, true
		}
		fallbacks = append(fallbacks, at.method+": "+err.Error())
	}
	return "", fallbacks, false
}

// TerminalPlan lists the terminal methods tried, in order, for cfg.
// The copyable cd command always follows them.
func TerminalPlan(cfg Config) []string {
	switch cfg.Terminal {
	case "", TerminalCommand:
		if len(cfg.TerminalCommand) > 0 {
			return []string{MethodTerminalCommand}
		}
	}
	return nil
}

// terminal opens a terminal at dir through the configured command, or
// returns a copyable cd / resume command when none is configured or it fails.
func (s *System) terminal(dir string, resume []string) Result {
	var attempts []attempt
	for _, m := range TerminalPlan(s.cfg) {
		if m == MethodTerminalCommand {
			attempts = append(attempts, attempt{m, func() error {
				return s.run.Start(dir, TerminalCommandArgv(s.cfg.TerminalCommand, dir))
			}})
		}
	}
	cd := CDCommand(dir)
	resumeCopy := ""
	if resume != nil {
		resumeCopy = cd + " && " + strings.Join(resume, " ")
	}
	method, fallbacks, ok := first(attempts)
	if !ok {
		r := Result{Method: MethodCopy, Copy: cd, Fallbacks: fallbacks,
			Message: "Could not open a terminal; copy the cd command instead."}
		if len(attempts) == 0 {
			r.Message = "No terminal launcher is configured (set dash.terminal_command in ~/.wgo/config.toml); copy the cd command instead."
		}
		if resume != nil {
			r.Copy = resumeCopy
			r.Message = strings.Replace(r.Message, "copy the cd command", "copy the resume command", 1)
		}
		return r
	}
	r := Result{Launched: true, Method: method, Fallbacks: fallbacks}
	if resume == nil {
		r.Message = "Opened a " + methodName(method) + " tab at the workspace."
		return r
	}
	r.Message = "Opened " + methodName(method) + " at the workspace; it cannot run the resume command itself, so paste it there."
	r.Copy = strings.Join(resume, " ")
	return r
}

func methodName(m string) string {
	if m == MethodTerminalCommand {
		return "configured terminal"
	}
	return m
}

// editor opens path in the configured editor, then code, else returns the
// path to copy.
func (s *System) editor(ctx context.Context, path string, line int) Result {
	var exes []struct{ method, exe string }
	if s.cfg.Editor != "" {
		exes = append(exes, struct{ method, exe string }{MethodEditor, s.cfg.Editor})
	}
	exes = append(exes, struct{ method, exe string }{MethodCode, "code"})
	var attempts []attempt
	lineUsed := false
	for _, e := range exes {
		attempts = append(attempts, attempt{e.method, func() error {
			exe, err := s.run.LookPath(e.exe)
			if err != nil {
				return fmt.Errorf("%s not found on PATH", e.exe)
			}
			argv, ok := EditorArgv(exe, path, line)
			if err := s.run.Run(ctx, "", argv); err != nil {
				return err
			}
			lineUsed = ok
			return nil
		}})
	}
	method, fallbacks, ok := first(attempts)
	name := filepath.Base(path)
	if !ok {
		return Result{Method: MethodCopy, Copy: path, Fallbacks: fallbacks,
			Message: "No editor could be opened (set dash.editor, or install code); copy the path instead."}
	}
	r := Result{Launched: true, Method: method, Fallbacks: fallbacks}
	switch {
	case line > 0 && lineUsed:
		r.Message = fmt.Sprintf("Opened %s at line %d in %s.", name, line, method)
	case line > 0:
		r.Message = fmt.Sprintf("Opened %s in %s; it cannot jump to a line, so look for line %d.", name, method, line)
	default:
		r.Message = "Opened " + name + " in " + method + "."
	}
	return r
}
