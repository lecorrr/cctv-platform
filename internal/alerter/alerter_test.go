package alerter_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/alerter"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/testenv"
	"github.com/lecorrr/cctv-platform/internal/watchlist"
)

type fakeStore struct {
	mu        sync.Mutex
	entries   []watchlist.Entry
	down      bool
	sightings []alert.Sighting
}

func (f *fakeStore) WatchedPlates(context.Context) ([]watchlist.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errors.New("PostgreSQL is away")
	}
	return f.entries, nil
}

func (f *fakeStore) RecordSighting(_ context.Context, s alert.Sighting) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sightings = append(f.sightings, s)
	return true, nil
}

func (f *fakeStore) set(down bool, plates ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down, f.entries = down, nil
	for _, p := range plates {
		f.entries = append(f.entries, watchlist.Entry{ID: uuid.New(), Plate: p})
	}
}

func read(plate string, confidence float32) detection.Detection {
	d := detection.Detection{ID: uuid.New(), CameraID: uuid.New(), SeenAt: time.Now(), ReceivedAt: time.Now()}
	if plate != "" {
		d.Plate = &detection.PlateRead{Text: plate, Confidence: confidence}
	}
	return d
}

func start(t *testing.T, store *fakeStore) (*alerter.Alerter, func() int) {
	t.Helper()
	var mu sync.Mutex
	announced := 0
	a := alerter.New(store, func() { mu.Lock(); defer mu.Unlock(); announced++ }, testenv.Logger(t))
	go func() { _ = a.KeepWatchlist(t.Context()) }()
	return a, func() int { mu.Lock(); defer mu.Unlock(); return announced }
}

func ready(t *testing.T, a *alerter.Alerter) {
	t.Helper()
	require.Eventually(t, func() bool { return a.Ready(t.Context()) == nil }, 5*time.Second, 5*time.Millisecond)
}

func TestHandleRecordsMatchesOnly(t *testing.T) {
	store := &fakeStore{}
	store.set(false, "AA1234BO")
	a, announced := start(t, store)
	ready(t, a)
	exact, misread := read("AA1234BO", 0.99), read("AA12348O", 0.6)
	require.NoError(t, a.Handle(t.Context(), []detection.Detection{read("", 0), exact, read("KA0001AA", 0.9), misread}))
	require.Len(t, store.sightings, 2)
	assert.Equal(t, exact.ID, store.sightings[0].DetectionID)
	assert.False(t, store.sightings[0].Lookalike)
	assert.Equal(t, misread.ID, store.sightings[1].DetectionID)
	assert.True(t, store.sightings[1].Lookalike)
	assert.Equal(t, 1, announced())

	require.NoError(t, a.Handle(t.Context(), []detection.Detection{read("KA0001AA", 0.9)}))
	assert.Equal(t, 1, announced(), "nothing new, nothing to announce")
}

func TestDetectionsWaitForTheWatchlist(t *testing.T) {
	store := &fakeStore{}
	store.set(true)
	a, _ := start(t, store)
	seen := []detection.Detection{read("AA1234BB", 0.99)}
	require.Error(t, a.Handle(t.Context(), seen), "an empty list would swallow the detection")
	store.set(false, "AA1234BB")
	ready(t, a)
	require.NoError(t, a.Handle(t.Context(), seen))
	assert.Len(t, store.sightings, 1)
}

func TestReloadAndOutage(t *testing.T) {
	store := &fakeStore{}
	store.set(false)
	a, _ := start(t, store)
	ready(t, a)
	store.set(false, "AA1234BB")
	a.Reload()
	seen := []detection.Detection{read("AA1234BB", 0.99)}
	matched := func() bool {
		require.NoError(t, a.Handle(t.Context(), seen))
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.sightings) > 0
	}
	require.Eventually(t, matched, 5*time.Second, 5*time.Millisecond)

	store.set(true)
	a.Reload()
	time.Sleep(50 * time.Millisecond)
	assert.True(t, matched(), "the last known list stays in use while PostgreSQL is away")
}
