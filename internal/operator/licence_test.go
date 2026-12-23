//go:build integration

package operator_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/licence"
)

// licensed installs a licence that ended some days ago, or will end when they are negative.
func (i *installation) licensed(endedDaysAgo int, features ...licence.Feature) {
	i.t.Helper()
	record, _, err := i.owner.LicenceRecord(i.t.Context())
	require.NoError(i.t, err)
	issued := time.Now().AddDate(-1, 0, 0)
	terms, err := licence.NewTerms(record.Installation, "Bridge", issued, time.Now().AddDate(0, 0, -endedDaysAgo), 10, features)
	require.NoError(i.t, err)
	text, err := terms.Sign(i.vendor)
	require.NoError(i.t, err)
	require.NoError(i.t, i.owner.InstallLicence(i.t.Context(), "admin", terms, text))
	i.readLicence()
	i.serve()
}

func TestTheLicence(t *testing.T) {
	i := install(t)
	i.withRecordings()
	supervisor := i.signIn("supervisor")
	car := i.seen(i.north, time.Hour, "AA1234BB", vector(1))
	search := func() int {
		status, _ := i.call(supervisor, "POST", "/v1/searches/detections", lastDay(nil))
		return status
	}
	similar := func() int {
		status, _ := i.call(supervisor, "POST", "/v1/searches/similar-vehicles", lastDay(object{"detection_id": car.ID}))
		return status
	}
	status, answer := i.call(i.signIn("operator"), "GET", "/v1/licence", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "trial", answer["state"])
	assert.Equal(t, []any{"search", "appearance-search", "video", "exchange"}, answer["features"])
	assert.Equal(t, object{"used": 2.0, "covered": 16.0}, answer["cameras"])
	assert.Equal(t, http.StatusOK, search())
	assert.Equal(t, http.StatusOK, similar())

	i.licensed(-100, licence.Video)
	_, answer = i.call(supervisor, "GET", "/v1/licence", nil)
	assert.Equal(t, "valid", answer["state"])
	assert.Equal(t, "Bridge", answer["customer"])
	assert.Equal(t, time.Now().AddDate(0, 0, 100).Add(-time.Second).UTC().Format(time.DateOnly), answer["last_day"])
	assert.Equal(t, http.StatusOK, search())
	assert.Equal(t, http.StatusForbidden, similar(), "it was not paid for")

	i.licensed(29, licence.AppearanceSearch)
	_, answer = i.call(supervisor, "GET", "/v1/licence", nil)
	assert.Equal(t, "grace", answer["state"])
	assert.Equal(t, http.StatusOK, search())
	assert.Equal(t, http.StatusOK, similar())
}

func TestTheEndOfALicenceBlindsNobody(t *testing.T) {
	i := install(t)
	server := i.withRecordings()
	i.licensed(31, licence.AppearanceSearch, licence.Video)
	i.connect("north 1")
	supervisor := i.signIn("supervisor")
	status, answer := i.call(supervisor, "POST", "/v1/searches/detections", lastDay(nil))
	assert.Equal(t, http.StatusForbidden, status)
	assert.Contains(t, answer["detail"], "its last day was")
	status, _ = i.call(supervisor, "POST", "/v1/searches/similar-vehicles", lastDay(object{"detection_id": uuid.NewString()}))
	assert.Equal(t, http.StatusForbidden, status)
	_, answer = i.call(supervisor, "GET", "/v1/licence", nil)
	assert.Equal(t, "ended", answer["state"])
	assert.Empty(t, answer["features"])
	assert.NotContains(t, answer, "until")

	events, _ := i.follow(supervisor, "")
	i.raiseAlert(supervisor, "AA1234BB", i.north) // a new plate is watched, and the vehicle comes
	_, a := next(t, events)
	path := "/v1/alerts/" + a["id"].(string)
	status, _ = i.call(supervisor, "POST", path+"/acknowledge", nil)
	assert.Equal(t, http.StatusOK, status)
	status, _ = i.call(supervisor, "POST", path+"/close", object{"outcome": "confirmed"})
	assert.Equal(t, http.StatusOK, status)
	status, _, _ = i.watch(supervisor, "POST", "/v1/cameras/"+i.north.String()+"/recordings/playback", playback(server.from))
	assert.Equal(t, http.StatusOK, status, "the recordings belong to the customer")
	status, _ = i.call(i.signIn("auditor"), "GET", "/v1/audit-records/verification", nil)
	assert.Equal(t, http.StatusOK, status)
}
