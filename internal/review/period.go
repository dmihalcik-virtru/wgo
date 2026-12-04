package review

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const dateLayout = "2006-01-02"

var periodSpecRe = regexp.MustCompile(`^(\d{4})(?:-([HQ])([1-4]))?$`)

// MonthRange is one calendar month spanned by a review period.
type MonthRange struct {
	Key   string    // YYYY-MM
	First time.Time // YYYY-MM-01 UTC
	Last  time.Time // YYYY-MM-DD (last day of month) UTC
}

// ParseDate parses a YYYY-MM-DD calendar date in UTC.
func ParseDate(s string) (time.Time, error) {
	t, err := time.Parse(dateLayout, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid date %q (expected YYYY-MM-DD): %w", s, err)
	}
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), nil
}

func dateOnlyUTC(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func lastDayOfMonth(year int, month time.Month) time.Time {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC)
}

// ParsePeriod parses a period spec ("2026", "2026-H1", "2026-Q3", or "A..B")
// into UTC calendar date bounds and a run label. When until passes today, it
// clamps to today and suffixes the label with "-to-YYYY-MM-DD".
func ParsePeriod(spec string, today time.Time) (since, until time.Time, label string, err error) {
	today = dateOnlyUTC(today)
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return time.Time{}, time.Time{}, "", fmt.Errorf("empty period; use 2026, 2026-H1, 2026-Q3 or A..B")
	}

	if strings.Contains(spec, "..") {
		a, b, _ := strings.Cut(spec, "..")
		since, err = ParseDate(a)
		if err != nil {
			return time.Time{}, time.Time{}, "", fmt.Errorf("period start: %w", err)
		}
		if strings.TrimSpace(b) == "" {
			until = today
		} else {
			until, err = ParseDate(b)
			if err != nil {
				return time.Time{}, time.Time{}, "", fmt.Errorf("period end: %w", err)
			}
		}
	} else if m := periodSpecRe.FindStringSubmatch(spec); m != nil {
		year, _ := strconv.Atoi(m[1])
		kind := m[2]
		if kind == "" {
			since = time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
			until = time.Date(year, time.December, 31, 0, 0, 0, 0, time.UTC)
		} else {
			n, _ := strconv.Atoi(m[3])
			per := 3
			if kind == "H" {
				if n > 2 {
					return time.Time{}, time.Time{}, "", fmt.Errorf("bad half: %s", spec)
				}
				per = 6
			}
			sm := time.Month((n-1)*per + 1)
			em := sm + time.Month(per-1)
			since = time.Date(year, sm, 1, 0, 0, 0, 0, time.UTC)
			until = lastDayOfMonth(year, em)
		}
	} else {
		return time.Time{}, time.Time{}, "", fmt.Errorf("unrecognised period %q; use 2026, 2026-H1, 2026-Q3 or A..B", spec)
	}

	label = strings.ReplaceAll(spec, "..", "_")
	if until.After(today) {
		until = today
		label = fmt.Sprintf("%s-to-%s", label, today.Format(dateLayout))
	}
	if since.After(until) {
		return time.Time{}, time.Time{}, "", fmt.Errorf("period starts %s, after %s", since.Format(dateLayout), until.Format(dateLayout))
	}
	return since, until, label, nil
}

// Months returns every calendar month overlapping [since, until], inclusive.
func Months(since, until time.Time) []MonthRange {
	since = dateOnlyUTC(since)
	until = dateOnlyUTC(until)
	if since.After(until) {
		return nil
	}
	var out []MonthRange
	y, m := since.Year(), since.Month()
	ey, em := until.Year(), until.Month()
	for y < ey || (y == ey && m <= em) {
		first := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
		last := lastDayOfMonth(y, m)
		out = append(out, MonthRange{
			Key:   fmt.Sprintf("%04d-%02d", y, int(m)),
			First: first,
			Last:  last,
		})
		if m == time.December {
			y++
			m = time.January
		} else {
			m++
		}
	}
	return out
}

// MonthIsClosed reports whether a monthly cache fetched at fetchedAt is final
// for a month ending on last. A cache is final only once fetched a full UTC
// day after the month ended, accounting for UTC search boundaries and indexing
// lag. Both timezone-aware RFC3339 timestamps and naive ISO timestamps (written
// by older caches) are accepted.
func MonthIsClosed(last time.Time, fetchedAt string) bool {
	fetchedAt = strings.TrimSpace(fetchedAt)
	if fetchedAt == "" {
		return false
	}
	cutoff := dateOnlyUTC(last).AddDate(0, 0, 1)

	if t, err := time.Parse(time.RFC3339Nano, fetchedAt); err == nil {
		return dateOnlyUTC(t.UTC()).After(cutoff)
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		dateLayout,
	} {
		if t, err := time.Parse(layout, fetchedAt); err == nil {
			return dateOnlyUTC(t).After(cutoff)
		}
	}
	return false
}

// InPeriod reports whether the YYYY-MM-DD prefix of timestamp ts falls inside
// [since, until] inclusive.
func InPeriod(ts string, since, until time.Time) bool {
	if len(ts) < len(dateLayout) {
		return false
	}
	d, err := ParseDate(ts[:len(dateLayout)])
	if err != nil {
		return false
	}
	since = dateOnlyUTC(since)
	until = dateOnlyUTC(until)
	return !d.Before(since) && !d.After(until)
}
