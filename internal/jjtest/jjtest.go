// Package jjtest provides helpers for tests that drive a real `jj` binary.
// Helpers create repositories under t.TempDir(), configure a deterministic
// author identity, and clean up automatically via testing.T cleanup hooks.
package jjtest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/jj"
)

// RequireJJ skips the test if `jj` is not on PATH. The CI image is expected
// to install jj; locally, contributors can `brew install jj` (or equivalent).
func RequireJJ(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("jj"); err != nil {
		t.Skip("jj binary not found on PATH; skipping integration test")
	}
}

// SetIdentity pins a deterministic jj author/committer identity for the
// current test via the JJ_USER/JJ_EMAIL environment variables. Tests that
// build repos with jj.GitInit directly (bypassing NewRepo) and then create
// or push commits must call this: CI has no global jj config, so without an
// identity jj records commits with an empty author/committer and refuses to
// push them ("Won't push commit ... since it has no author and/or committer
// set"). Locally this is masked by the contributor's global jj config.
func SetIdentity(t *testing.T) {
	t.Helper()
	t.Setenv("JJ_USER", "wgo-test")
	t.Setenv("JJ_EMAIL", "wgo-test@example.com")
}

// NewBareRemote creates an empty bare git repo (zero commits, no refs) inside
// t.TempDir() and returns its path. It stands in for a brand-new GitHub repo,
// which reports a default_branch but has nothing to resolve it to.
func NewBareRemote(t *testing.T) string {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "remote.git")
	if err := os.MkdirAll(remote, 0o755); err != nil {
		t.Fatalf("mkdir bare remote: %v", err)
	}
	cmd := exec.Command("git", "init", "--bare", "-q", remote)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v: %s", err, out)
	}
	return remote
}

// NewEmptyRepo creates a colocated jj repo with zero commits — unlike NewRepo
// it deliberately skips `jj describe`, so @ is an undescribed change whose only
// parent is root() — with origin pointed at remote. Use it to exercise the
// commitless-remote paths.
func NewEmptyRepo(t *testing.T, remote string) (string, *jj.CLIClient) {
	t.Helper()
	RequireJJ(t)
	repo := t.TempDir()
	runJJ(t, repo, "git", "init", "--colocate")
	SetIdentity(t)
	runJJ(t, repo, "config", "set", "--repo", "user.name", "wgo-test")
	runJJ(t, repo, "config", "set", "--repo", "user.email", "wgo-test@example.com")
	runJJ(t, repo, "git", "remote", "add", "origin", remote)
	return repo, jj.NewCLI()
}

// NewRepo creates a fresh colocated jj repo inside t.TempDir(), seeds an
// initial described commit, and returns the repo root plus a CLIClient
// pointing at the system `jj` binary.
func NewRepo(t *testing.T) (string, *jj.CLIClient) {
	t.Helper()
	RequireJJ(t)
	repo := t.TempDir()
	runJJ(t, repo, "git", "init", "--colocate")
	// jj reads user identity from XDG config / env; pin both so tests are
	// deterministic without touching the contributor's global jj config.
	SetIdentity(t)
	runJJ(t, repo, "config", "set", "--repo", "user.name", "wgo-test")
	runJJ(t, repo, "config", "set", "--repo", "user.email", "wgo-test@example.com")
	runJJ(t, repo, "describe", "-m", "initial")
	return repo, jj.NewCLI()
}

// NewWorkspace creates an additional workspace at <repo>/../<name>-ws and
// returns its absolute path. It pins the parent to @- so jj >= 0.48 (which
// changed the default parent to heads(::@ & immutable())) matches the
// historical jj workspace add behavior expected by test fixtures.
func NewWorkspace(t *testing.T, repo, name string) string {
	t.Helper()
	RequireJJ(t)
	parent := filepath.Dir(repo)
	dest := filepath.Join(parent, name+"-ws")
	runJJ(t, repo, "workspace", "add", "--name", name, "-r", "@-", dest)
	return dest
}

// Commit writes the given files into the workspace at workspacePath, sets
// the current change's description to msg, and starts a fresh empty change
// on top. After Commit returns, @- is the just-described change.
func Commit(t *testing.T, workspacePath, msg string, files map[string]string) {
	t.Helper()
	RequireJJ(t)
	for name, body := range files {
		full := filepath.Join(workspacePath, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
	runJJ(t, workspacePath, "describe", "-m", msg)
	runJJ(t, workspacePath, "new")
}

// Bookmark creates a bookmark at the given revset. Errors if the bookmark
// already exists.
func Bookmark(t *testing.T, repo, name, revset string) {
	t.Helper()
	RequireJJ(t)
	runJJ(t, repo, "bookmark", "create", name, "-r", revset)
}

// OpCount returns the number of operations in the op log of the repo at dir.
// It reads with --ignore-working-copy, so counting never adds a snapshot
// operation of its own. Tests compare counts before and after an action to
// prove the action created no operation.
func OpCount(t *testing.T, dir string) int {
	t.Helper()
	RequireJJ(t)
	cmd := exec.Command("jj", "--ignore-working-copy", "op", "log", "--no-graph", "-T", `"x\n"`)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("jj op log (in %s): %v\nstderr: %s", dir, err, stderr.String())
	}
	return bytes.Count(stdout.Bytes(), []byte("x\n"))
}

// runJJ executes jj inside dir, failing the test on non-zero exit. Stderr
// is included verbatim in the failure message.
func runJJ(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("jj", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("jj %v (in %s): %v\nstderr: %s", args, dir, err, stderr.String())
	}
}
