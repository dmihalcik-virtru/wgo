package jiracache

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dmihalcik-virtru/wgo/internal/atomicfile"
	"github.com/dmihalcik-virtru/wgo/internal/store"
)

// PlanningTTL is the freshness window for a board-wide planning search.
const PlanningTTL = 15 * time.Minute

// DefaultPlanningLimit is the maximum number of board tickets retained from
// one search. The fetcher requests one extra to detect truncation.
const DefaultPlanningLimit = 500

// PlanningRequest identifies the board population and sprint window. Active
// and Future are sorted sprint IDs from the board's current sprint list.
type PlanningRequest struct {
	Board  int   `json:"board"`
	Limit  int   `json:"limit"`
	Active []int `json:"active,omitempty"`
	Future []int `json:"future,omitempty"`
}

// PlanningSprint is the returned membership of one future sprint.
type PlanningSprint struct {
	ID   int      `json:"id"`
	Keys []string `json:"keys"`
}

// BoardPlanning is one bounded search of a board's future sprints and
// unscheduled backlog. Returned is the number of readable tickets retained;
// Skipped makes unreadable results visible instead of silently shrinking it.
type BoardPlanning struct {
	Request    PlanningRequest  `json:"request"`
	FilterID   int              `json:"filter_id"`
	Site       string           `json:"site,omitempty"`
	Tickets    []SprintTicket   `json:"tickets"`
	Sprints    []PlanningSprint `json:"sprints"`
	Candidates []string         `json:"candidates"`
	Returned   int              `json:"returned"`
	Truncated  bool             `json:"truncated,omitempty"`
	Skipped    int              `json:"skipped,omitempty"`
}

type PlanningFetcher interface {
	FetchPlanning(PlanningRequest) (BoardPlanning, error)
}

type PlanningContextFetcher interface {
	FetchPlanningContext(context.Context, PlanningRequest) (BoardPlanning, error)
}

type planningEntry struct {
	Data        BoardPlanning `json:"data"`
	FetchedAt   time.Time     `json:"fetched_at"`
	AttemptedAt time.Time     `json:"attempted_at,omitzero"`
	Failed      bool          `json:"failed,omitempty"`
	Error       string        `json:"error,omitempty"`
}

type PlanningResult struct {
	Data      BoardPlanning
	State     State
	FetchedAt time.Time
	Failed    bool
	Err       string
	Retry     bool
}

// ReadPlanning only reads the cache. A failed refresh with old data is stale;
// a failed first refresh is a negative entry, retried after negativeTTL.
func ReadPlanning(req PlanningRequest) PlanningResult {
	path, err := planningPath(req.Board)
	if err != nil {
		return PlanningResult{}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			logf("jira planning cache: read %s: %v", path, err)
		}
		return PlanningResult{Retry: true}
	}
	var e planningEntry
	if err := json.Unmarshal(raw, &e); err != nil {
		logf("jira planning cache: corrupt %s: %v", path, err)
		return PlanningResult{Retry: true}
	}
	r := PlanningResult{Data: e.Data, State: Fresh, FetchedAt: e.FetchedAt, Failed: e.Failed, Err: e.Error}
	r.Retry = e.Error == "" || e.AttemptedAt.IsZero() || time.Since(e.AttemptedAt) >= negativeTTL
	ttl := PlanningTTL
	if e.Failed || e.Error != "" || e.Data.Skipped > 0 {
		ttl = negativeTTL
	}
	if e.Error != "" || time.Since(e.FetchedAt) >= ttl || !samePlanningRequest(e.Data.Request, req) {
		r.State = Stale
	}
	if !samePlanningRequest(e.Data.Request, req) {
		r.Retry = true
	}
	return r
}

func samePlanningRequest(a, b PlanningRequest) bool {
	return a.Board == b.Board && a.Limit == b.Limit && slices.Equal(a.Active, b.Active) && slices.Equal(a.Future, b.Future)
}

// RefreshPlanningContext writes a complete search atomically. On failure it
// keeps the last good tickets and their original timestamp, with the error;
// a cold failure records an error with no usable data.
func RefreshPlanningContext(ctx context.Context, f PlanningFetcher, req PlanningRequest) error {
	if f == nil {
		return nil
	}
	var data BoardPlanning
	var err error
	if cf, ok := f.(PlanningContextFetcher); ok {
		data, err = cf.FetchPlanningContext(ctx, req)
	} else {
		data, err = f.FetchPlanning(req)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		prev := ReadPlanning(req)
		e := planningEntry{Data: prev.Data, FetchedAt: prev.FetchedAt, AttemptedAt: time.Now(), Failed: prev.State == Miss || prev.Failed, Error: err.Error()}
		if e.Failed {
			e.Data = BoardPlanning{Request: req}
			e.FetchedAt = time.Now()
		}
		if werr := writePlanning(req.Board, e); werr != nil {
			logf("jira planning cache: record failure: %v", werr)
		}
		return err
	}
	data.Request = req
	if err := writePlanning(req.Board, planningEntry{Data: data, FetchedAt: time.Now(), AttemptedAt: time.Now()}); err != nil {
		return fmt.Errorf("jira planning cache write: %w", err)
	}
	return nil
}

func LockPlanningRefresh(board int, window time.Duration) bool {
	path, err := planningPath(board)
	if err != nil {
		return false
	}
	lock := strings.TrimSuffix(path, ".json") + ".lock"
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		return false
	}
	return acquireLease(lock, window)
}

func writePlanning(board int, e planningEntry) error {
	path, err := planningPath(board)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, raw, 0o644)
}

func planningPath(board int) (string, error) {
	s, err := store.New()
	if err != nil {
		return "", err
	}
	return filepath.Join(s.BaseDir(), "cache", "jira", "planning", "board-"+strconv.Itoa(board)+".json"), nil
}
