//go:build integration

package testenv

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/lecorrr/cctv-platform/internal/mediamtx"
)

// Camera is the address of a camera that always sends. It is in the recording server itself.
const Camera = "rtsp://camera:test@127.0.0.1:8554/camera" //nolint:gosec // it exists in the test's containers only

// MediaMTX is a recording server with the deployed configuration. Tests share it, each with cameras of its own.
type MediaMTX struct {
	ControlURL, PlaybackURL string
}

// StartMediaMTX needs TEST_MEDIA_CONTROL_URL and TEST_MEDIA_PLAYBACK_URL.
func StartMediaMTX(t *testing.T) MediaMTX {
	t.Helper()
	return MediaMTX{ControlURL: Require(t, "TEST_MEDIA_CONTROL_URL"), PlaybackURL: Require(t, "TEST_MEDIA_PLAYBACK_URL")}
}

func (MediaMTX) Access(user string) mediamtx.Access {
	return mediamtx.Access{User: user, Password: "test"}
}

func (m MediaMTX) Control() *mediamtx.Control {
	return mediamtx.NewControl(m.ControlURL, m.Access("recorder"))
}

func (m MediaMTX) Recordings(user string) *mediamtx.Recordings {
	return mediamtx.NewRecordings(m.PlaybackURL, m.Access(user))
}

// Name is a camera that no other test uses. It is forgotten when the test ends.
func (m MediaMTX) Name(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.New()
	m.ForgetLater(t, id)
	return id
}

// ForgetLater removes a camera from the server when the test ends.
func (m MediaMTX) ForgetLater(t *testing.T, camera uuid.UUID) {
	t.Cleanup(func() {
		if err := m.Control().Forget(context.Background(), camera.String()); err != nil && !errors.Is(err, mediamtx.ErrNotFound) {
			t.Errorf("forget the camera: %v", err)
		}
	})
}
