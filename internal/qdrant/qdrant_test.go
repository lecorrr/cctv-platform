//go:build integration

package qdrant_test

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
	"github.com/lecorrr/cctv-platform/internal/testenv"
)

var (
	gate, bridge = uuid.New(), uuid.New()
	now          = time.Now().UTC().Truncate(time.Millisecond)
	random       = rand.New(rand.NewPCG(1, 2))
)

func open(t *testing.T) *qdrant.Index {
	t.Helper()
	index, err := qdrant.Open(testenv.StartQdrant(t))
	require.NoError(t, err)
	t.Cleanup(func() { index.Close() })
	return index
}

func vector() []float32 {
	v := make([]float32, detection.VectorSize)
	for i := range v {
		v[i] = float32(random.NormFloat64())
	}
	return v
}

// near is the same car in another picture.
func near(v []float32, noise float64) []float32 {
	out := make([]float32, len(v))
	for i := range v {
		out[i] = v[i] + float32(random.NormFloat64()*noise)
	}
	return out
}

func seen(t *testing.T, camera uuid.UUID, ago time.Duration, model string, v []float32) detection.Detection {
	t.Helper()
	a, err := detection.NewAppearance(model, v)
	require.NoError(t, err)
	return detection.Detection{ID: uuid.New(), CameraID: camera, SeenAt: now.Add(-ago), ReceivedAt: now, Appearance: a}
}

func TestSimilarRanksAndFilters(t *testing.T) {
	index := open(t)
	car := vector()
	original := seen(t, gate, time.Hour, "reid-v1", car)
	closeMatch := seen(t, gate, 2*time.Hour, "reid-v1", near(car, 0.1))
	looser := seen(t, bridge, 3*time.Hour, "reid-v1", near(car, 0.6))
	old := seen(t, gate, 50*time.Hour, "reid-v1", near(car, 0.1))
	otherModel := seen(t, gate, time.Hour, "reid-v2", near(car, 0.1))
	stranger := seen(t, gate, time.Hour, "reid-v1", vector())
	bare := detection.Detection{ID: uuid.New(), CameraID: gate, SeenAt: now, ReceivedAt: now}
	all := []detection.Detection{original, closeMatch, looser, old, otherModel, stranger, bare}
	require.NoError(t, index.Upsert(t.Context(), all))
	require.NoError(t, index.Upsert(t.Context(), all), "the stream delivers at least once")

	like, err := index.Find(t.Context(), original.ID)
	require.NoError(t, err)
	assert.Equal(t, qdrant.Point{ID: original.ID, CameraID: gate, SeenAt: original.SeenAt, Model: "reid-v1"}, like)

	q := qdrant.Query{Like: like, Cameras: []uuid.UUID{gate, bridge}, From: now.Add(-24 * time.Hour), To: now, Limit: 10}
	found, err := index.Similar(t.Context(), q)
	require.NoError(t, err)
	require.Len(t, found, 3)
	assert.Equal(t, []uuid.UUID{closeMatch.ID, looser.ID, stranger.ID}, []uuid.UUID{found[0].ID, found[1].ID, found[2].ID})
	assert.Greater(t, found[0].Score, float32(0.95))
	assert.Less(t, found[2].Score, float32(0.5))

	q.Cameras = []uuid.UUID{bridge}
	found, err = index.Similar(t.Context(), q)
	require.NoError(t, err)
	require.Len(t, found, 1, "a camera that was not asked for stays out")
	assert.Equal(t, looser.ID, found[0].ID)

	q.Cameras = nil
	found, err = index.Similar(t.Context(), q)
	require.NoError(t, err)
	assert.Empty(t, found, "no cameras means no results, not all of them")

	_, err = index.Find(t.Context(), bare.ID)
	assert.ErrorIs(t, err, qdrant.ErrNotFound)
}

func TestRetention(t *testing.T) {
	index := open(t)
	old, fresh := seen(t, gate, 100*24*time.Hour, "reid-v1", vector()), seen(t, gate, time.Hour, "reid-v1", vector())
	require.NoError(t, index.Upsert(t.Context(), []detection.Detection{old, fresh}))
	require.NoError(t, index.DeleteBefore(t.Context(), now.Add(-92*24*time.Hour)))
	_, err := index.Find(t.Context(), old.ID)
	require.ErrorIs(t, err, qdrant.ErrNotFound)
	_, err = index.Find(t.Context(), fresh.ID)
	require.NoError(t, err)
	count, err := index.Count(t.Context())
	require.NoError(t, err)
	assert.EqualValues(t, 1, count)
}

func TestSetupCanRunAgain(t *testing.T) {
	assert.NoError(t, open(t).Setup(t.Context()))
}
