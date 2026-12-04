package review

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func d(y int, m time.Month, day int) time.Time {
	return time.Date(y, m, day, 0, 0, 0, 0, time.UTC)
}

func TestParsePeriod(t *testing.T) {
	today := d(2026, time.October, 9)

	since, until, label, err := ParsePeriod("2026", today)
	require.NoError(t, err)
	assert.Equal(t, d(2026, time.January, 1), since)
	assert.Equal(t, today, until)
	assert.Equal(t, "2026-to-2026-10-09", label)

	since, until, label, err = ParsePeriod("2025", today)
	require.NoError(t, err)
	assert.Equal(t, d(2025, time.January, 1), since)
	assert.Equal(t, d(2025, time.December, 31), until)
	assert.Equal(t, "2025", label)

	since, until, label, err = ParsePeriod("2026-H1", today)
	require.NoError(t, err)
	assert.Equal(t, d(2026, time.January, 1), since)
	assert.Equal(t, d(2026, time.June, 30), until)
	assert.Equal(t, "2026-H1", label)

	since, until, label, err = ParsePeriod("2026-Q3", today)
	require.NoError(t, err)
	assert.Equal(t, d(2026, time.July, 1), since)
	assert.Equal(t, d(2026, time.September, 30), until)
	assert.Equal(t, "2026-Q3", label)

	since, until, label, err = ParsePeriod("2026-03-01..2026-06-30", today)
	require.NoError(t, err)
	assert.Equal(t, d(2026, time.March, 1), since)
	assert.Equal(t, d(2026, time.June, 30), until)
	assert.Equal(t, "2026-03-01_2026-06-30", label)

	since, until, label, err = ParsePeriod("2026-08-01..", today)
	require.NoError(t, err)
	assert.Equal(t, d(2026, time.August, 1), since)
	assert.Equal(t, today, until)
	assert.Equal(t, "2026-08-01_", label)

	_, _, _, err = ParsePeriod("2026-H3", today)
	require.ErrorContains(t, err, "bad half")

	_, _, _, err = ParsePeriod("nonsense", today)
	require.ErrorContains(t, err, "unrecognised period")

	_, _, _, err = ParsePeriod("2026-06-01..2026-05-01", today)
	require.ErrorContains(t, err, "after")
}

func TestMonthIsClosed(t *testing.T) {
	last := d(2026, time.March, 31)
	assert.False(t, MonthIsClosed(last, ""))
	assert.False(t, MonthIsClosed(last, "2026-04-01T08:00:00+00:00"))
	assert.True(t, MonthIsClosed(last, "2026-04-02T00:30:00+00:00"))

	// 08:00 on Apr 2 in UTC+10 is still Apr 1 in UTC.
	assert.False(t, MonthIsClosed(last, "2026-04-02T08:00:00+10:00"))

	// Naive timestamps from older caches.
	assert.False(t, MonthIsClosed(last, "2026-04-01T23:00:00"))
	assert.True(t, MonthIsClosed(last, "2026-04-02T00:00:00"))
}

func TestMonthsAndInPeriod(t *testing.T) {
	ms := Months(d(2025, time.November, 15), d(2026, time.February, 2))
	require.Len(t, ms, 4)
	assert.Equal(t, "2025-11", ms[0].Key)
	assert.Equal(t, d(2025, time.November, 30), ms[0].Last)
	assert.Equal(t, "2026-02", ms[3].Key)
	assert.Equal(t, d(2026, time.February, 28), ms[3].Last)

	assert.True(t, InPeriod("2026-01-01T12:00:00Z", d(2026, time.January, 1), d(2026, time.January, 31)))
	assert.False(t, InPeriod("2025-12-31T23:59:59Z", d(2026, time.January, 1), d(2026, time.January, 31)))
	assert.False(t, InPeriod("", d(2026, time.January, 1), d(2026, time.January, 31)))
}
