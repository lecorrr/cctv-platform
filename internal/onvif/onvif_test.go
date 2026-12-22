package onvif_test

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/onvif"
	"github.com/lecorrr/cctv-platform/internal/sim"
)

const password = `pass & <word> "ї"`

// simulated is a camera whose clock is wrong and that checks the password.
func simulated(t *testing.T) string {
	t.Helper()
	scene, err := sim.NewScene("Gate 1")
	require.NoError(t, err)
	cameras := &sim.VideoCameras{User: "viewer", Password: password, RTSPHost: "elsewhere.example:8554", Scenes: map[string]*sim.Scene{"gate-1": scene}}
	server := httptest.NewServer(cameras.Handler())
	t.Cleanup(server.Close)
	return server.URL + "/onvif/gate-1/service"
}

func TestAskingACameraForItsVideo(t *testing.T) {
	address := simulated(t)
	camera, err := onvif.Connect(t.Context(), address, onvif.Options{User: "viewer", Password: password})
	require.NoError(t, err)
	info, err := camera.Information(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "camsim", info.Model)
	profiles, err := camera.Profiles(t.Context())
	require.NoError(t, err)
	require.Len(t, profiles, 1)
	assert.Equal(t, onvif.Profile{Token: "main", Name: "Main stream", Encoding: "H264", Width: 640, Height: 360, Rate: 10}, profiles[0])
	stream, err := camera.StreamURL(t.Context(), profiles[0])
	require.NoError(t, err)
	assert.Equal(t, "rtsp://127.0.0.1:8554/gate-1", stream.String(), "the camera's own idea of its host is not believed")

	camera, err = onvif.Connect(t.Context(), address, onvif.Options{User: "viewer", Password: password, AnyHost: true})
	require.NoError(t, err)
	stream, err = camera.StreamURL(t.Context(), profiles[0])
	require.NoError(t, err)
	assert.Equal(t, "rtsp://elsewhere.example:8554/gate-1", stream.String())
	_, err = camera.StreamURL(t.Context(), onvif.Profile{Token: "none"})
	require.ErrorContains(t, err, "there is no such profile")
}

func TestAWrongPassword(t *testing.T) {
	address := simulated(t)
	for name, options := range map[string]onvif.Options{
		"wrong password": {User: "viewer", Password: "guess"}, "wrong user": {User: "admin", Password: password}, "no user": {},
	} {
		t.Run(name, func(t *testing.T) {
			camera, err := onvif.Connect(t.Context(), address, options)
			require.NoError(t, err, "the clock and the services are open to everybody")
			_, err = camera.Information(t.Context())
			require.ErrorIs(t, err, onvif.ErrRefused)
			_, err = camera.Profiles(t.Context())
			require.ErrorIs(t, err, onvif.ErrRefused)
		})
	}
}

const soap = `<e:Envelope xmlns:e="http://www.w3.org/2003/05/soap-envelope"><e:Body>%s</e:Body></e:Envelope>`

func TestTheLargestStreamComesFirst(t *testing.T) {
	profile := func(token string, width, height int) string {
		return fmt.Sprintf(`<Profiles token="%s"><VideoEncoderConfiguration><Encoding>H264</Encoding><Resolution><Width>%d</Width><Height>%d</Height></Resolution></VideoEncoderConfiguration></Profiles>`, token, width, height)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		question, _ := io.ReadAll(r.Body)
		_, port, _ := net.SplitHostPort(r.Host)
		switch {
		case strings.Contains(string(question), "GetCapabilities"):
			fmt.Fprintf(w, soap, `<r><Capabilities><Media><XAddr>http://10.0.0.1:`+port+`/media</XAddr></Media></Capabilities></r>`)
		case strings.Contains(string(question), "GetProfiles") && r.URL.Path == "/media":
			fmt.Fprintf(w, soap, `<r>`+profile("sub", 640, 360)+profile("main", 2560, 1440)+`<Profiles token="audio"/>`+profile("third", 1280, 720)+`</r>`)
		default:
			fmt.Fprintf(w, soap, "<x/>")
		}
	}))
	defer server.Close()
	camera, err := onvif.Connect(t.Context(), server.URL, onvif.Options{})
	require.NoError(t, err)
	profiles, err := camera.Profiles(t.Context())
	require.NoError(t, err, "10.0.0.1 is only the camera's own idea of its address")
	var tokens []string
	for _, p := range profiles {
		tokens = append(tokens, p.Token)
	}
	assert.Equal(t, []string{"main", "third", "sub"}, tokens, "without the one that has no video")
}

func TestACameraCannotSendUsElsewhere(t *testing.T) {
	visited := false
	inside := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { visited = true }))
	defer inside.Close()
	camera := httptest.NewServer(http.RedirectHandler(inside.URL, http.StatusTemporaryRedirect))
	defer camera.Close()
	_, err := onvif.Connect(t.Context(), camera.URL, onvif.Options{User: "viewer", Password: password})
	require.Error(t, err)
	assert.False(t, visited, "the redirect was followed")
}

func TestAddressesThatAreNoCamera(t *testing.T) {
	for _, address := range []string{"", "ftp://192.0.2.1", "http://", "://"} {
		_, err := onvif.Connect(t.Context(), address, onvif.Options{})
		require.ErrorContains(t, err, "is not the address of a camera", "%q", address)
	}
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<html><body>Router") }))
	defer page.Close()
	_, err := onvif.Connect(t.Context(), strings.TrimPrefix(page.URL, "http://"), onvif.Options{})
	require.ErrorContains(t, err, "no SOAP")
	parsed, err := url.Parse(page.URL)
	require.NoError(t, err)
	assert.ErrorContains(t, func() error { _, err := onvif.Connect(t.Context(), page.URL, onvif.Options{}); return err }(), parsed.Host)
}
