package opencode

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallUpgradeAndUninstallPreserveConfig(t *testing.T) {
	dir := t.TempDir()
	other := `{"package":"./other","options":{"nested":[{"x":1}]}}`
	original := "{\n  // keep this comment\n  \"permissions\": {\"shell\": \"ask\"},\n  \"plugins\": [" + other + ",],\n}\n"
	config := filepath.Join(dir, "opencode.jsonc")
	if err := os.WriteFile(config, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	in := Installer{Dir: dir, Out: &out, Commands: true}
	if err := in.Run(false); err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(installed), "// keep this comment") || !strings.Contains(string(installed), other) || !strings.Contains(string(installed), registration) {
		t.Fatalf("config lost content: %s", installed)
	}
	info, err := os.Stat(config)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("permissions changed: %v", info.Mode())
	}
	if _, err := os.Stat(filepath.Join(dir, "commands", "wgo.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "plugins", "wgo", "gui-experimental.cjs")); err != nil {
		t.Fatal(err)
	}
	enabled := strings.Replace(string(installed), `"./plugins/wgo"`, `{"package":"./plugins/wgo", /* opt in */ "options":{"taskContext":true,},}`, 1)
	if err := os.WriteFile(config, []byte(enabled), 0600); err != nil {
		t.Fatal(err)
	}
	for _, issue := range in.Check() {
		if strings.Contains(issue, "does not register") || strings.Contains(issue, "plugins must") || strings.Contains(issue, "plugin objects") {
			t.Fatalf("enabled registration was not recognized: %s", issue)
		}
	}
	out.Reset()
	if err := in.Run(false); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("idempotent upgrade changed files: %s", out.String())
	}
	if err := in.Run(true); err != nil {
		t.Fatal(err)
	}
	final, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(final), registration) || !strings.Contains(string(final), other) || !strings.Contains(string(final), "// keep this comment") {
		t.Fatalf("uninstall damaged config: %s", final)
	}
	if _, err := os.Stat(filepath.Join(dir, "commands", "wgo.md")); !os.IsNotExist(err) {
		t.Fatalf("command remains: %v", err)
	}
}

func TestDryRunAndOwnership(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	in := Installer{Dir: dir, Out: &out, DryRun: true, Commands: true}
	if err := in.Run(false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "index.ts") || !strings.Contains(out.String(), "wgo.md") || !strings.Contains(out.String(), "opencode.jsonc") || !strings.Contains(out.String(), ".wgo-manifest.json") {
		t.Fatalf("incomplete dry run: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "plugins")); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote files: %v", err)
	}
	in.DryRun = false
	if err := in.Run(false); err != nil {
		t.Fatal(err)
	}
	plugin := filepath.Join(dir, "plugins", "wgo", "index.ts")
	if err := os.WriteFile(plugin, []byte("user edit"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := in.Run(true); err == nil || !strings.Contains(err.Error(), "modified") {
		t.Fatalf("uninstall should preserve edits: %v", err)
	}
	if got, err := os.ReadFile(plugin); err != nil || string(got) != "user edit" {
		t.Fatalf("edit lost: %q, %v", got, err)
	}
}

func TestConfigRegistrationSurgical(t *testing.T) {
	for _, source := range []string{
		"{ // leading\n \"plugins\": [\"./other\" /* keep */], \"x\": 1}\n",
		"{\"x\": 1, // comment\n}\n",
		"{}",
	} {
		added, changed, err := updateConfig([]byte(source), true)
		if err != nil || !changed {
			t.Fatalf("add %q: %v", source, err)
		}
		if _, _, err := tokens(added); err != nil {
			t.Fatalf("invalid after add: %s: %v", added, err)
		}
		removed, changed, err := updateConfig(added, false)
		if err != nil || !changed {
			t.Fatalf("remove %q: %v", added, err)
		}
		if _, _, err := tokens(removed); err != nil {
			t.Fatalf("invalid after remove: %s: %v", removed, err)
		}
		if strings.Contains(string(removed), registration) {
			t.Fatalf("registration remains: %s", removed)
		}
	}
}

func TestCheckReportsDriftAndMissingRegistration(t *testing.T) {
	dir := t.TempDir()
	in := Installer{Dir: dir, Commands: false}
	if err := in.Run(false); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "opencode.jsonc")
	if err := os.WriteFile(config, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	plugin := filepath.Join(dir, "plugins", "wgo", "index.ts")
	if err := os.WriteFile(plugin, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	issues := strings.Join(in.Check(), "\n")
	if !strings.Contains(issues, "does not register") || !strings.Contains(issues, "differs from this wgo binary") {
		t.Fatalf("missing diagnostics: %s", issues)
	}
}

func TestConfigDir(t *testing.T) {
	if got := ConfigDir("/home/me", "", ""); got != "/home/me/.config/opencode" {
		t.Fatal(got)
	}
	if got := ConfigDir("/home/me", "", "/xdg"); got != "/xdg/opencode" {
		t.Fatal(got)
	}
	if got := ConfigDir("/home/me", "/custom", "/xdg"); got != "/custom" {
		t.Fatal(got)
	}
}

func TestCheckDistinguishesMissingToolsAndConfig(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	in := Installer{Dir: t.TempDir()}
	issues := strings.Join(in.Check(), "\n")
	for _, expected := range []string{"opencode is missing", "wgo is missing", "jj is missing", "opencode.jsonc is missing", "plugin is not installed"} {
		if !strings.Contains(issues, expected) {
			t.Fatalf("missing %q in %s", expected, issues)
		}
	}
}
