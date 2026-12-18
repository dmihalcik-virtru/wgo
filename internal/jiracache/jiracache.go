// Package jiracache is a cross-invocation on-disk cache for a ticket's live
// Jira status, living under ~/.wgo/cache/jira/<ticket>.json. It lets
// `wgo statusline` show a ticket's Jira status without any synchronous twg
// call: the read path serves whatever is on disk (fresh or stale) and never
// blocks, while a background `_refresh-jira` warms the entry. `wgo .` blocks
// only on a cold miss (SyncOnMiss), serving from disk on every render after.
//
// It deliberately mirrors internal/prcache; the only structural difference is
// that a Jira status is repo-independent, so entries are keyed by ticket alone
// rather than by remote/repo/branch.
package jiracache

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/github"
	"github.com/dmihalcik-virtru/wgo/internal/store"
)

// Logf, when non-nil, receives diagnostic messages for otherwise-swallowed
// cache faults (an unwritable or unreadable cache dir, a failed refresh spawn).
// It is nil by default so the hot path stays silent; cmd wires it to the
// WGO_DEBUG logger. Hot-path callers still ignore the underlying error — this
// only turns a persistently broken cache from an invisible failure into a
// diagnosable one.
var Logf func(format string, args ...any)

func logf(format string, args ...any) {
	if Logf != nil {
		Logf(format, args...)
	}
}

// negativeTTL bounds how long a failed-fetch (negative) entry is served before
// a retry. It is deliberately shorter than a normal TTL: a genuine twg/auth
// failure should be re-attempted soon, but not on every single render.
const negativeTTL = 2 * time.Minute

// State describes the freshness of a cache lookup.
type State int

const (
	// Miss means no usable cache entry exists (absent or unreadable).
	Miss State = iota
	// Stale means an entry exists but is older than the TTL.
	Stale
	// Fresh means an entry exists and is within the TTL.
	Fresh
)

// Info is the cached Jira data projected onto the context.
type Info struct {
	Status   string `json:"status"`             // status name, e.g. "In Review"
	Assignee string `json:"assignee,omitempty"` // assignee display name, if any
	// Site is the Jira host (e.g. "acme.atlassian.net") auto-detected from twg
	// when jira.site is not configured. Cached alongside the status so the
	// browse-link build never shells out to twg on the statusline hot path.
	Site string `json:"site,omitempty"`

	// The fields below are ticket facts for wgo dash (gh-98). An entry
	// written before they existed has none of them, so they are unknown
	// until its next refresh. Lists use omitzero: nil is unknown, [] none.

	Summary string `json:"summary,omitempty"`
	// StatusCategory is "todo", "in_progress" or "done".
	StatusCategory string      `json:"status_category,omitempty"`
	Type           string      `json:"type,omitempty"`
	Priority       string      `json:"priority,omitempty"`
	Sprints        []SprintRef `json:"sprints,omitzero"`
	StoryPoints    *float64    `json:"story_points,omitempty"`
	// StoryPointsKnown is set when the story points field was read, so a
	// nil StoryPoints means unestimated rather than unknown.
	StoryPointsKnown bool      `json:"story_points_known,omitempty"`
	Parent           *Parent   `json:"parent,omitempty"`
	Team             string    `json:"team,omitempty"`
	Components       []string  `json:"components,omitzero"`
	Labels           []string  `json:"labels,omitzero"`
	Resolution       string    `json:"resolution,omitempty"`
	ResolvedAt       time.Time `json:"resolved_at,omitzero"`
	CreatedAt        time.Time `json:"created_at,omitzero"`
	UpdatedAt        time.Time `json:"updated_at,omitzero"`
	AssigneeID       string    `json:"assignee_id,omitempty"`
	// Notes say which facts could not be read and why, naming the
	// [jira.fields] key to fix; wgo dash shows them as diagnostics.
	Notes []string `json:"notes,omitempty"`
	// Partial marks an entry whose fetch could not read every field (twg
	// refused them), so its custom field facts are unknown. It is served
	// under the shorter negativeTTL, so a full read is retried soon.
	Partial bool `json:"partial,omitempty"`
}

// SprintRef names a sprint a ticket is or was in.
type SprintRef struct {
	ID   int    `json:"id"`
	Name string `json:"name,omitempty"`
	// State is "active", "future" or "closed".
	State string `json:"state,omitempty"`
}

// Parent is a ticket's epic or parent issue.
type Parent struct {
	Key     string `json:"key"`
	Summary string `json:"summary,omitempty"`
	Type    string `json:"type,omitempty"`
}

// entry is the on-disk representation of a cached Jira lookup. Failed marks a
// negative entry written after a fetch error on a cold key; it is served under
// the shorter negativeTTL so a broken/absent twg is retried sooner than a real
// status would go stale.
type entry struct {
	Info      Info      `json:"info"`
	FetchedAt time.Time `json:"fetched_at"`
	Failed    bool      `json:"failed,omitempty"`
}

// Read returns the cached Jira info for a ticket and its freshness. It never
// makes a network call and never blocks. A Miss returns a zero Info — this
// covers an absent, unreadable, or corrupt entry (a fault, unlike a real
// absence, is reported via Logf). A cached empty status is a valid Fresh/Stale
// hit, so callers do not re-fetch a ticket that genuinely has no mappable
// status.
func Read(ticket string, ttl time.Duration) (Info, State) {
	info, state, _ := ReadFailed(ticket, ttl)
	return info, state
}

// ReadFailed is Read that also reports whether the entry is a negative one:
// the last fetch of a cold key failed (twg absent, auth error), so it
// carries no Info. Callers that must tell "lookup failing" apart from "no
// mappable status" use this instead of checking for an empty status.
func ReadFailed(ticket string, ttl time.Duration) (Info, State, bool) {
	path, err := jiraPath(ticket)
	if err != nil {
		return Info{}, Miss, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		// A missing entry is an ordinary cold cache; any other read error
		// (permissions, I/O) is a real fault worth surfacing under WGO_DEBUG.
		if !os.IsNotExist(err) {
			logf("jira cache: read %s: %v", path, err)
		}
		return Info{}, Miss, false
	}
	var e entry
	if err := json.Unmarshal(data, &e); err != nil {
		logf("jira cache: corrupt entry %s: %v", path, err)
		return Info{}, Miss, false
	}
	// A negative or partial entry expires under the shorter negativeTTL; a
	// normal entry under the caller's ttl.
	effTTL := ttl
	if (e.Failed || e.Info.Partial) && negativeTTL < ttl {
		effTTL = negativeTTL
	}
	if time.Since(e.FetchedAt) >= effTTL {
		return e.Info, Stale, e.Failed
	}
	return e.Info, Fresh, e.Failed
}

// Write stores the Jira info for a ticket, stamping the current time. The write
// is atomic (temp file + rename) so a killed writer never leaves a truncated
// entry for a concurrent reader. The temp file gets a unique name so two
// concurrent writers never clobber each other's temp before the rename.
func Write(ticket string, info Info) error {
	return writeEntry(ticket, entry{Info: info, FetchedAt: time.Now()})
}

// writeNegative stamps a short-lived negative entry for a ticket so a cold key
// whose fetch failed (no twg, auth error) is not re-fetched on every render;
// see negativeTTL. It never overwrites a usable positive entry — callers gate
// on a cold Miss first.
func writeNegative(ticket string) error {
	return writeEntry(ticket, entry{FetchedAt: time.Now(), Failed: true})
}

// writeEntry atomically persists e for a ticket (temp file + rename with a
// unique temp name), the shared write path behind Write and writeNegative.
func writeEntry(ticket string, e entry) error {
	path, err := jiraPath(ticket)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(&e, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// LockRefresh reports whether a background refresh should be started now for
// this ticket. Acquisition is atomic (O_CREATE|O_EXCL) so that when no lease
// exists exactly one concurrent caller wins; rapid re-renders back off for
// `window`, and a stale lease (older than window) is reclaimed so a killed
// refresher never wedges the key permanently. Best-effort: on any error it
// returns false (skip the refresh) rather than risk a stampede.
func LockRefresh(ticket string, window time.Duration) bool {
	path, err := jiraPath(ticket)
	if err != nil {
		return false
	}
	lock := strings.TrimSuffix(path, ".json") + ".lock"
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		return false
	}
	return acquireLease(lock, window)
}

// acquireLease atomically creates the lock file, returning true only for the
// single caller that created it. If the lock already exists it is reclaimed
// (and re-acquired) only when older than window.
func acquireLease(lock string, window time.Duration) bool {
	if f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); err == nil {
		_ = f.Close()
		return true
	} else if !os.IsExist(err) {
		return false
	}
	// Lock exists: reclaim only once it has aged past the back-off window.
	fi, err := os.Stat(lock)
	if err != nil || time.Since(fi.ModTime()) < window {
		return false
	}
	if err := os.Remove(lock); err != nil {
		return false
	}
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return false // lost the reclaim race to another caller
	}
	_ = f.Close()
	return true
}

// jiraPath returns the cache file path for a ticket:
// ~/.wgo/cache/jira/<sanitized-ticket>.json.
func jiraPath(ticket string) (string, error) {
	s, err := store.New()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(s.BaseDir(), "cache", "jira")
	return filepath.Join(dir, github.SanitizeBranch(ticket)+".json"), nil
}
