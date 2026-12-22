package search_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/search"
)

var end = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

func TestWindowsCoverTheRangeOnce(t *testing.T) {
	for _, length := range []time.Duration{time.Second, 24 * time.Hour, 25 * time.Hour, 30 * 24 * time.Hour, search.MaxRange} {
		from := end.Add(-length)
		windows := slices.Collect(search.Windows(from, end))
		require.NotEmpty(t, windows)
		assert.Equal(t, end, windows[0].To, "the newest piece comes first")
		assert.Equal(t, from, windows[len(windows)-1].From)
		for i := 1; i < len(windows); i++ {
			assert.Equal(t, windows[i-1].From, windows[i].To, "no gap and no overlap")
		}
		for _, w := range windows {
			assert.True(t, w.From.Before(w.To))
		}
	}
	assert.Len(t, slices.Collect(search.Windows(end.Add(-search.MaxRange), end)), 5)
}

func TestWindowsOfAnEmptyRange(t *testing.T) {
	assert.Empty(t, slices.Collect(search.Windows(end, end)))
}

func TestCheckRange(t *testing.T) {
	require.NoError(t, search.CheckRange(end.Add(-search.MaxRange), end))
	require.ErrorIs(t, search.CheckRange(end.Add(-search.MaxRange-time.Second), end), search.ErrInvalid)
	require.ErrorIs(t, search.CheckRange(end, end), search.ErrInvalid)
	assert.ErrorIs(t, search.CheckRange(end, end.Add(-time.Hour)), search.ErrInvalid)
}

func TestCursor(t *testing.T) {
	want := search.Position{SeenAt: end.Add(123 * time.Millisecond), ID: uuid.New()}
	got, err := search.ParseCursor(want.Cursor())
	require.NoError(t, err)
	assert.Equal(t, want, got)
	for _, damaged := range []string{"", "!!", "e30", want.Cursor()[:20]} {
		_, err := search.ParseCursor(damaged)
		assert.ErrorIs(t, err, search.ErrInvalid, "%q", damaged)
	}
}
