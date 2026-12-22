package mediamtx_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/mediamtx"
	"github.com/lecorrr/cctv-platform/internal/video"
)

var access = mediamtx.Access{User: "recorder", Password: "p&ss"}

func TestManyCamerasComeInPages(t *testing.T) {
	const cameras = 230
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, _ := r.BasicAuth()
		assert.Equal(t, "recorder p&ss", user+" "+password)
		page, size := number(t, r, "page"), number(t, r, "itemsPerPage")
		items := []map[string]any{}
		for i := page * size; i < min((page+1)*size, cameras); i++ {
			items = append(items, map[string]any{"name": fmt.Sprint("camera ", i), "online": true, "recording": true, "availableTime": "2026-12-22T22:26:48.633033537+02:00"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"itemCount": cameras, "pageCount": (cameras + size - 1) / size, "items": items})
	}))
	defer server.Close()
	control := mediamtx.NewControl(server.URL+"/", access)
	names, err := control.Cameras(t.Context())
	require.NoError(t, err)
	assert.Len(t, names, cameras)
	states, err := control.States(t.Context())
	require.NoError(t, err)
	assert.Len(t, states, cameras)
	assert.True(t, states["camera 229"].Recorded)
	assert.Equal(t, 2026, states["camera 229"].Since.Year())
}

func number(t *testing.T, r *http.Request, name string) int {
	n, err := strconv.Atoi(r.URL.Query().Get(name))
	assert.NoError(t, err)
	return n
}

func TestTroubleIsToldApartFromNoRecording(t *testing.T) {
	span := video.Around(time.Now())
	for status, want := range map[int]error{
		http.StatusNotFound:            mediamtx.ErrNotFound,
		http.StatusBadRequest:          mediamtx.ErrUnavailable, // it does not know the camera, for now
		http.StatusUnauthorized:        mediamtx.ErrUnavailable,
		http.StatusInternalServerError: mediamtx.ErrUnavailable,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"status":"error","error":"the reason"}`)
			}))
			defer server.Close()
			recordings := mediamtx.NewRecordings(server.URL, access)
			_, err := recordings.Cut(t.Context(), "camera", span)
			require.ErrorIs(t, err, want)
			require.ErrorContains(t, err, "the reason")
			parts, err := recordings.List(t.Context(), "camera", span)
			assert.Empty(t, parts)
			if want == mediamtx.ErrNotFound { //nolint:errorlint // it is the value itself
				require.NoError(t, err, "nothing was recorded, which is an answer")
			} else {
				require.ErrorIs(t, err, want)
			}
		})
	}
	away := mediamtx.NewControl("http://127.0.0.1:1", access)
	err := away.Ping(t.Context())
	require.ErrorIs(t, err, mediamtx.ErrUnavailable)
}
