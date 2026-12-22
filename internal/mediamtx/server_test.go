//go:build integration

package mediamtx_test

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/mediamtx"
	"github.com/lecorrr/cctv-platform/internal/testenv"
	"github.com/lecorrr/cctv-platform/internal/video"
)

func TestRecordingARealStream(t *testing.T) {
	server := testenv.StartMediaMTX(t)
	control, recordings := server.Control(), server.Recordings("api")
	name := server.Name(t).String()

	require.NoError(t, control.Record(t.Context(), name, testenv.Camera, false))
	state := func(c *assert.CollectT) mediamtx.State {
		states, err := control.States(t.Context())
		assert.NoError(c, err)
		return states[name]
	}
	require.EventuallyWithT(t, func(c *assert.CollectT) { assert.True(c, state(c).Recorded) }, 15*time.Second, 200*time.Millisecond)
	names, err := control.Cameras(t.Context())
	require.NoError(t, err)
	assert.True(t, names[name])
	require.ErrorIs(t, control.Record(t.Context(), name, testenv.Camera, false), mediamtx.ErrUnavailable, "it is there already")

	wanted := video.Span{From: time.Now().Add(2 * time.Second), To: time.Now().Add(6 * time.Second)}
	time.Sleep(3 * time.Second)
	// The recorder tells all cameras again after its own restart. That must not interrupt a recording.
	require.NoError(t, control.Record(t.Context(), name, testenv.Camera, true))
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		parts, err := recordings.List(t.Context(), name, wanted)
		assert.NoError(c, err)
		piece, found := video.Pick(parts, wanted)
		assert.True(c, found && piece.Covers(wanted), "%v of %v", parts, wanted)
	}, 15*time.Second, 500*time.Millisecond)
	cut, err := recordings.Cut(t.Context(), name, wanted)
	require.NoError(t, err)
	file, err := io.ReadAll(cut)
	require.NoError(t, err)
	require.NoError(t, cut.Close())
	length, err := video.CheckMP4(bytes.NewReader(file), int64(len(file)))
	require.NoError(t, err)
	assert.InDelta(t, wanted.Duration().Seconds(), length.Seconds(), 0.3)

	before := video.Span{From: wanted.From.Add(-time.Hour), To: wanted.To.Add(-time.Hour)}
	parts, err := recordings.List(t.Context(), name, before)
	require.NoError(t, err)
	assert.Empty(t, parts)
	_, err = recordings.Cut(t.Context(), name, before)
	require.ErrorIs(t, err, mediamtx.ErrNotFound)

	// A wrong password is reported, and the new address takes effect.
	require.NoError(t, control.Record(t.Context(), name, "rtsp://camera:wrong@127.0.0.1:8554/camera", true))
	require.EventuallyWithT(t, func(c *assert.CollectT) { assert.Contains(c, state(c).Problem, "401") }, 20*time.Second, 200*time.Millisecond)

	require.NoError(t, control.Forget(t.Context(), name))
	require.ErrorIs(t, control.Forget(t.Context(), name), mediamtx.ErrNotFound)
	_, err = recordings.Cut(t.Context(), name, wanted)
	require.ErrorIs(t, err, mediamtx.ErrUnavailable, "a camera that the server does not know may come back")
}

func TestTheAPIMayOnlyPlay(t *testing.T) {
	server := testenv.StartMediaMTX(t)
	control := mediamtx.NewControl(server.ControlURL, server.Access("api"))
	_, err := control.Cameras(t.Context())
	require.ErrorIs(t, err, mediamtx.ErrUnavailable)
	require.ErrorContains(t, err, "401")
	require.Error(t, control.Record(t.Context(), uuid.NewString(), testenv.Camera, false))
}
