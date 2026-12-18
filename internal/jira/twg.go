package jira

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dmihalcik-virtru/wgo/internal/config"
)

// ErrMissingTWG means the optional Jira integration is unavailable.
var ErrMissingTWG = errors.New("twg not found on PATH or at ~/.local/bin/twg")

// BinaryPath finds twg without requiring ~/.local/bin on PATH.
func BinaryPath() (string, error) {
	if path, err := exec.LookPath("twg"); err == nil {
		return path, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		path := filepath.Join(home, ".local", "bin", "twg")
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return path, nil
		}
	}
	return "", ErrMissingTWG
}

type envelope struct {
	APIVersion string          `json:"apiVersion"`
	OK         *bool           `json:"ok"`
	Data       json.RawMessage `json:"data"`
	PageInfo   paginationInfo  `json:"pageInfo"`
	Error      struct {
		Code    string `json:"code"`
		Kind    string `json:"kind"`
		Message string `json:"message"`
	} `json:"error"`
	Meta struct {
		Partial bool `json:"partial"`
	} `json:"meta"`
}

type paginationInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	NextCursor  string `json:"nextCursor"`
}

// exitPartial is twg's exit status for a successful but partial read, such
// as a bulk-get where some keys were not returned. The envelope still holds
// the found items and per-item errors for the rest.
const exitPartial = 3

// maxErrOutput caps how much of twg's raw output an error carries; a failed
// --full bulk-get can print megabytes of JSON.
const maxErrOutput = 500

// runContext returns the data of a twg response. Callers that paginate use
// runEnvelopeContext to read top-level pageInfo as well.
func runContext(ctx context.Context, args ...string) (json.RawMessage, error) {
	env, err := runEnvelopeContext(ctx, args...)
	if err != nil {
		return nil, err
	}
	return env.Data, nil
}

// runEnvelopeContext is the single subprocess boundary for Jira operations.
// Every call uses agent defaults and asks for an unabridged v2 JSON envelope.
func runEnvelopeContext(ctx context.Context, args ...string) (envelope, error) {
	path, err := BinaryPath()
	if err != nil {
		return envelope{}, err
	}
	fullArgs := make([]string, 0, len(args)+7)
	if cfg := config.Get(); cfg != nil && cfg.Jira.Site != "" {
		fullArgs = append(fullArgs, "--site", cfg.Jira.Site)
	}
	fullArgs = append(fullArgs, args...)
	fullArgs = append(fullArgs, "-o", "json", "--output-summary", "none")
	cmd := exec.CommandContext(ctx, path, fullArgs...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = append(os.Environ(), "TWG_AGENT_DEFAULTS=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return envelope{}, ctx.Err()
	}
	var env envelope
	parseErr := json.Unmarshal(stdout.Bytes(), &env)
	if parseErr == nil && (env.APIVersion != "" || env.OK != nil || len(env.Data) > 0 || env.Error.Message != "") {
		if (env.OK != nil && !*env.OK) || env.Error.Code != "" || env.Error.Message != "" {
			msg := strings.TrimSpace(env.Error.Message)
			if msg == "" {
				msg = "request failed"
			}
			if env.Error.Code != "" {
				msg = env.Error.Code + ": " + msg
			}
			if strings.EqualFold(env.Error.Kind, "authentication") || IsAuthError(msg+" "+env.Error.Kind) {
				return envelope{}, fmt.Errorf("%w: %s", ErrNotLoggedIn, msg)
			}
			return envelope{}, fmt.Errorf("twg %s: %s", strings.Join(args, " "), msg)
		}
		if runErr == nil || isPartialBulkGet(runErr, env, args) {
			if env.APIVersion != "v2" {
				return envelope{}, fmt.Errorf("twg %s: unsupported API version %q", strings.Join(args, " "), env.APIVersion)
			}
			if len(env.Data) == 0 {
				return envelope{}, fmt.Errorf("twg %s: response has no data", strings.Join(args, " "))
			}
			return env, nil
		}
	}
	message := strings.TrimSpace(stderr.String())
	if message == "" {
		message = strings.TrimSpace(stdout.String())
	}
	if IsAuthError(message) {
		return envelope{}, fmt.Errorf("%w: %s", ErrNotLoggedIn, truncate(message, maxErrOutput))
	}
	if runErr != nil {
		return envelope{}, fmt.Errorf("twg %s: %w: %s", strings.Join(args, " "), runErr, truncate(message, maxErrOutput))
	}
	return envelope{}, fmt.Errorf("twg %s: invalid JSON envelope: %w", strings.Join(args, " "), parseErr)
}

// isPartialBulkGet accepts a bulk response with per-item outcomes. twg exits 3
// when some keys succeeded and 1 when every key failed; in the latter case,
// require an error for every requested key before treating the data as usable.
func isPartialBulkGet(runErr error, env envelope, args []string) bool {
	if !env.Meta.Partial || len(args) < 4 || args[0] != "jira" || args[1] != "workitem" || args[2] != "bulk-get" {
		return false
	}
	var exitErr *exec.ExitError
	if !errors.As(runErr, &exitErr) {
		return false
	}
	switch exitErr.ExitCode() {
	case exitPartial:
		return true
	case 1:
		return allBulkItemsFailed(args[3:], env.Data)
	default:
		return false
	}
}

func allBulkItemsFailed(args []string, data json.RawMessage) bool {
	requested := make(map[string]bool)
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			break
		}
		requested[arg] = true
	}
	if len(requested) == 0 {
		return false
	}
	var page struct {
		Items []struct {
			Input string `json:"input"`
			OK    bool   `json:"ok"`
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &page); err != nil || len(page.Items) != len(requested) {
		return false
	}
	for _, item := range page.Items {
		if !requested[item.Input] || item.OK || (strings.TrimSpace(item.Error.Code) == "" && strings.TrimSpace(item.Error.Message) == "") {
			return false
		}
		delete(requested, item.Input)
	}
	return len(requested) == 0
}

// truncate shortens s to at most n bytes, noting how much was dropped.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return fmt.Sprintf("%s… (%d more bytes)", s[:n], len(s)-n)
}
