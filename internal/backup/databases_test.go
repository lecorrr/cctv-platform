//go:build integration

package backup_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/backup"
	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
	"github.com/lecorrr/cctv-platform/internal/search"
	"github.com/lecorrr/cctv-platform/internal/testenv"
)

// real starts databases of their own for the test.
func real(t *testing.T, folder string) (backup.Files, *clickhouse.Store, *qdrant.Index) {
	t.Helper()
	events, err := clickhouse.Open(testenv.StartClickHouse(t))
	require.NoError(t, err)
	t.Cleanup(func() { events.Close() })
	index, err := qdrant.Open(testenv.StartQdrant(t))
	require.NoError(t, err)
	t.Cleanup(func() { index.Close() })
	return backup.Files{Folder: folder, Events: events, Vectors: index, Report: func(backup.Day) {}}, events, index
}

func TestTheDatabasesComeBackAsTheyWere(t *testing.T) {
	folder := t.TempDir()
	from, events, index := real(t, folder)
	made := newDatabase()
	// More vectors than Qdrant returns at once, and times at both ends of a day.
	made.add(2500, today.Add(-time.Millisecond))
	made.add(10, today)
	for part := range slices.Chunk(made.all(), 500) {
		require.NoError(t, events.Insert(t.Context(), part))
		require.NoError(t, index.Upsert(t.Context(), part))
	}
	require.NoError(t, events.Insert(t.Context(), made.all()[:100]), "the stream delivers some of them again")
	require.NoError(t, from.Write(t.Context()))
	days, err := from.Days()
	require.NoError(t, err)
	assert.Equal(t, []backup.Day{
		{Start: today, Detections: 10, Vectors: 6}, {Start: today.AddDate(0, 0, -1), Detections: 2500, Vectors: 1666},
	}, days)

	to, events, index := real(t, folder)
	require.NoError(t, to.Read(t.Context()))
	count, err := events.Count(t.Context())
	require.NoError(t, err)
	assert.EqualValues(t, 2510, count)
	for _, want := range []detection.Detection{made.all()[0], made.all()[1], made.all()[2509]} {
		found, err := events.Get(t.Context(), []clickhouse.Key{{CameraID: want.CameraID, SeenAt: want.SeenAt, ID: want.ID}})
		require.NoError(t, err)
		require.Len(t, found, 1)
		appearance := want.Appearance
		want.Appearance = nil
		assert.Equal(t, want, found[0].Detection)
		point, err := index.Find(t.Context(), want.ID)
		if appearance == nil {
			require.ErrorIs(t, err, qdrant.ErrNotFound)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, qdrant.Point{ID: want.ID, CameraID: want.CameraID, SeenAt: want.SeenAt, Model: "m1"}, point)
	}

	// A backup of what came back is the same, vectors included.
	second := to
	second.Folder = t.TempDir()
	require.NoError(t, second.Write(t.Context()))
	require.Equal(t, names(t, folder), names(t, second.Folder))
	for _, name := range names(t, folder) {
		first, err := os.ReadFile(filepath.Join(folder, name))
		require.NoError(t, err)
		again, err := os.ReadFile(filepath.Join(second.Folder, name))
		require.NoError(t, err)
		assert.True(t, bytes.Equal(first, again), name)
	}

	// The plate index is filled by the same inserts.
	found, err := events.Search(t.Context(), search.Query{
		From: today.AddDate(0, 0, -1), To: today.AddDate(0, 0, 1), Limit: 5, Cameras: cameras(made.all()),
		Plate: &search.PlateQuery{Text: "AA1234B8", Match: search.Similar, MaxDistance: 1},
	})
	require.NoError(t, err)
	assert.Len(t, found, 5)
}

func (db *database) all() []detection.Detection {
	all := make([]detection.Detection, 0, len(db.detections))
	for _, d := range db.detections {
		all = append(all, d)
	}
	slices.SortFunc(all, byID(func(d detection.Detection) uuid.UUID { return d.ID }))
	return all
}

func cameras(detections []detection.Detection) []uuid.UUID {
	ids := make([]uuid.UUID, len(detections))
	for i, d := range detections {
		ids[i] = d.CameraID
	}
	return ids
}
