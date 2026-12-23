//go:build integration

package operator_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/access"
	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/gen/operatorapi"
	"github.com/lecorrr/cctv-platform/internal/licence"
	"github.com/lecorrr/cctv-platform/internal/licensing"
	"github.com/lecorrr/cctv-platform/internal/operator"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
	"github.com/lecorrr/cctv-platform/internal/relay"
	"github.com/lecorrr/cctv-platform/internal/testenv"
)

const password = "correct horse battery"

// installation is the API with all its databases. Everybody but petro sees the north camera, petro the south one.
type installation struct {
	t            *testing.T
	url          string
	db           *testenv.Postgres
	nats         *testenv.NATS
	owner        *postgres.Store
	alerter      *postgres.Store
	events       *clickhouse.Store
	vectors      *qdrant.Index
	deps         operator.Dependencies
	router       routers.Router
	vendor       licence.SigningKey
	north, south uuid.UUID
}

func install(t *testing.T) *installation {
	t.Helper()
	i := &installation{t: t, db: testenv.StartPostgres(t)}
	var err error
	i.owner, err = postgres.Open(t.Context(), i.db.OwnerURL(), "test")
	require.NoError(t, err)
	t.Cleanup(i.owner.Close)
	require.NoError(t, i.owner.EnsureInstallation(t.Context(), "setup"))
	i.alerter = i.db.Store("cctv_alerter")
	cameras, err := i.owner.AddDevice(t.Context(), "setup", "server", "key", []postgres.NewCamera{{Name: "north 1", Group: "north"}, {Name: "south 1", Group: "south"}}, 10)
	require.NoError(t, err)
	i.north, i.south = cameras[0], cameras[1]
	hash, err := operator.HashPassword("nobody", password)
	require.NoError(t, err)
	for login, role := range map[string]access.Role{"operator": access.Operator, "analyst": access.Analyst, "supervisor": access.Supervisor, "auditor": access.Auditor, "petro": access.Supervisor} {
		groups := []string{"north"}
		if login == "petro" {
			groups = []string{"south"}
		}
		require.NoError(t, i.owner.AddUser(t.Context(), "setup", postgres.NewUser{Login: login, PasswordHash: hash, Role: role, CameraGroups: groups}))
	}

	i.nats = testenv.StartNATS(t)
	i.nats.Setup()
	nc, js := i.nats.Connect("api")
	i.events, err = clickhouse.Open(testenv.StartClickHouse(t))
	require.NoError(t, err)
	i.vectors, err = qdrant.Open(testenv.StartQdrant(t))
	require.NoError(t, err)
	t.Cleanup(func() { i.events.Close(); i.vectors.Close() })
	store := i.db.Store("cctv_api")
	outbox := relay.New(store, js, testenv.Logger(t))
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = outbox.Run(ctx) }()
	i.deps = operator.Dependencies{Store: store, Events: i.events, Vectors: i.vectors, NATS: nc, Stream: js, Announce: outbox.Wake, Log: testenv.Logger(t)}
	i.vendor, err = licence.NewSigningKey("test")
	require.NoError(t, err)
	i.readLicence()
	t.Cleanup(func() { cancel(); <-stopped })
	i.serve()

	spec, err := operatorapi.GetSpec()
	require.NoError(t, err)
	spec.Servers = nil
	i.router, err = gorillamux.NewRouter(spec)
	require.NoError(t, err)
	return i
}

// readLicence is what the API does once a minute.
func (i *installation) readLicence() {
	i.t.Helper()
	keys, err := licence.ParseKeys(i.vendor.Public())
	require.NoError(i.t, err)
	i.deps.Licence = licensing.NewKeeper(i.deps.Store, keys, testenv.Logger(i.t))
}

// serve starts the API with the current dependencies.
func (i *installation) serve() {
	i.t.Helper()
	handler, err := operator.Handler(i.deps)
	require.NoError(i.t, err)
	server := httptest.NewServer(handler)
	i.t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	i.url = server.URL
}

// send returns the answer, and an error when it broke off.
func (i *installation) send(token, method, path string, body any) (status int, header http.Header, answer []byte, err error) {
	i.t.Helper()
	var data []byte
	if body != nil {
		data, err = json.Marshal(body)
		require.NoError(i.t, err)
	}
	req, err := http.NewRequestWithContext(i.t.Context(), method, i.url+path, bytes.NewReader(data))
	require.NoError(i.t, err)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(i.t, err)
	defer resp.Body.Close()
	assert.Equal(i.t, "no-store", resp.Header.Get("Cache-Control"), "%s %s", method, path)
	answer, err = io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, answer, err
}

// call also checks that the answer keeps the contract.
func (i *installation) call(token, method, path string, body any) (int, map[string]any) {
	i.t.Helper()
	status, header, answer, err := i.send(token, method, path, body)
	require.NoError(i.t, err)
	contractReq := httptest.NewRequestWithContext(i.t.Context(), method, path, nil)
	route, params, err := i.router.FindRoute(contractReq)
	require.NoError(i.t, err)
	assert.NoError(i.t, openapi3filter.ValidateResponse(i.t.Context(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: contractReq, PathParams: params, Route: route},
		Status:                 status, Header: header, Body: io.NopCloser(bytes.NewReader(answer)),
	}), "%s %s answered outside the contract: %s", method, path, answer)

	var decoded map[string]any
	if len(answer) > 0 && header.Get("Content-Type") != "video/mp4" {
		require.NoError(i.t, json.Unmarshal(answer, &decoded), "%s", answer)
	}
	return status, decoded
}

func (i *installation) signIn(login string) string {
	i.t.Helper()
	status, answer := i.call("", "POST", "/v1/sessions", object{"login": login, "password": password})
	require.Equal(i.t, http.StatusCreated, status, answer)
	return answer["token"].(string)
}

type object = map[string]any

func items(answer map[string]any) []object {
	var out []object
	for _, item := range answer["items"].([]any) {
		out = append(out, item.(object))
	}
	return out
}

func (i *installation) raiseAlert(token, plate string, camera uuid.UUID) {
	i.t.Helper()
	status, entry := i.call(token, "POST", "/v1/watch-entries", object{"plate": plate, "reason": "stolen, case 17-2026", "priority": "high"})
	if status == http.StatusConflict {
		_, list := i.call(token, "GET", "/v1/watch-entries", nil)
		entry = items(list)[0]
	}
	_, err := i.alerter.RecordSighting(i.t.Context(), alert.Sighting{
		DetectionID: uuid.New(), WatchEntryID: uuid.MustParse(entry["id"].(string)), CameraID: camera, PlateRead: plate, SeenAt: time.Now(),
	})
	require.NoError(i.t, err)
}

func (i *installation) seen(camera uuid.UUID, ago time.Duration, plate string, vector []float32) detection.Detection {
	i.t.Helper()
	appearance, err := detection.NewAppearance("reid-v1", vector)
	require.NoError(i.t, err)
	now := time.Now().UTC().Truncate(time.Millisecond)
	d := detection.Detection{ID: uuid.New(), CameraID: camera, SeenAt: now.Add(-ago), ReceivedAt: now, VehicleClass: "car", Colour: "red", Appearance: appearance}
	if plate != "" {
		d.Plate = &detection.PlateRead{Text: plate, Confidence: 0.8}
	}
	require.NoError(i.t, i.events.Insert(i.t.Context(), []detection.Detection{d}))
	require.NoError(i.t, i.vectors.Upsert(i.t.Context(), []detection.Detection{d}))
	return d
}

func vector(seed uint64) []float32 {
	random := rand.New(rand.NewPCG(seed, 1))
	v := make([]float32, detection.VectorSize)
	for i := range v {
		v[i] = float32(random.NormFloat64())
	}
	return v
}

func lastDay(changes object) object {
	body := object{"from": time.Now().Add(-24 * time.Hour).Format(time.RFC3339), "to": time.Now().Add(time.Minute).Format(time.RFC3339), "reason": "case 17-2026, stolen car"}
	maps.Copy(body, changes)
	return body
}

func TestRoles(t *testing.T) {
	i := install(t)
	i.raiseAlert(i.signIn("supervisor"), "AA1234BB", i.north)
	server := i.withRecordings()
	i.connect("north 1")
	id, recordings := uuid.NewString(), "/v1/cameras/"+i.north.String()+"/recordings"
	requests := []struct {
		method, path string
		body         any
		allowed      string
	}{
		{"GET", "/v1/sessions/current", nil, "operator analyst supervisor auditor"},
		{"GET", "/v1/licence", nil, "operator analyst supervisor auditor"},
		{"GET", "/v1/cameras", nil, "operator analyst supervisor"},
		{"GET", recordings + "?from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z", nil, "analyst supervisor"},
		{"POST", recordings + "/playback", playback(server.from), "analyst supervisor"},
		{"GET", "/v1/watch-entries", nil, "analyst supervisor"},
		{"POST", "/v1/watch-entries", object{"plate": "KA0001AA", "reason": "stolen, case 18-2026", "priority": "normal"}, "supervisor"},
		{"DELETE", "/v1/watch-entries/" + id, nil, "supervisor"},
		{"GET", "/v1/alerts", nil, "operator analyst supervisor"},
		{"GET", "/v1/alerts/" + id, nil, "operator analyst supervisor"},
		{"GET", "/v1/alerts/" + id + "/video", nil, "operator analyst supervisor"},
		{"POST", "/v1/alerts/" + id + "/acknowledge", nil, "operator analyst supervisor"},
		{"POST", "/v1/alerts/" + id + "/close", object{"outcome": "no_action"}, "operator analyst supervisor"},
		{"POST", "/v1/searches/detections", lastDay(nil), "analyst supervisor"},
		{"POST", "/v1/searches/similar-vehicles", lastDay(object{"detection_id": id}), "analyst supervisor"},
		{"POST", "/v1/searches/sites", lastDay(nil), "analyst supervisor"},
		{"GET", "/v1/sites", nil, "operator analyst supervisor"},
		{"GET", "/v1/site-alerts", nil, "operator analyst supervisor"},
		{"GET", "/v1/audit-records", nil, "auditor"},
		{"GET", "/v1/audit-records/verification", nil, "auditor"},
	}
	tokens := map[string]string{}
	for _, role := range access.Roles() {
		tokens[string(role)] = i.signIn(string(role))
	}
	for _, r := range requests {
		status, _ := i.call("", r.method, r.path, r.body)
		assert.Equal(t, http.StatusUnauthorized, status, "%s %s without a session", r.method, r.path)
		status, _ = i.call("made-up-token", r.method, r.path, r.body)
		assert.Equal(t, http.StatusUnauthorized, status, "%s %s with a made-up token", r.method, r.path)
		for role, token := range tokens {
			status, answer := i.call(token, r.method, r.path, r.body)
			if strings.Contains(r.allowed, role) {
				assert.NotContains(t, []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError}, status, "%s %s as %s: %v", r.method, r.path, role, answer)
			} else {
				assert.Equal(t, http.StatusForbidden, status, "%s %s as %s", r.method, r.path, role)
			}
		}
	}
	_, log := i.call(tokens["auditor"], "GET", "/v1/audit-records?action=access.denied&actor=operator", nil)
	assert.Len(t, items(log), 10, "refused requests are recorded")
}

func TestAnotherGroupsCamerasDoNotExist(t *testing.T) {
	i := install(t)
	supervisor, petro := i.signIn("supervisor"), i.signIn("petro")
	server := i.withRecordings()
	id, _ := i.storeVideo()
	car := i.seen(i.north, time.Hour, "AA1234BB", vector(1))

	_, list := i.call(petro, "GET", "/v1/alerts", nil)
	assert.Empty(t, items(list))
	_, list = i.call(petro, "GET", "/v1/cameras", nil)
	require.Len(t, items(list), 1)
	assert.Equal(t, "south 1", items(list)[0]["name"])
	recordings := "/v1/cameras/" + i.north.String() + "/recordings"
	status, _ := i.call(petro, "GET", recordings+"?from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z", nil)
	assert.Equal(t, http.StatusNotFound, status)
	status, _ = i.call(petro, "POST", recordings+"/playback", playback(server.from))
	assert.Equal(t, http.StatusNotFound, status)
	assert.Empty(t, server.asked)
	status, _ = i.call(petro, "GET", "/v1/alerts/"+id+"/video", nil)
	assert.Equal(t, http.StatusNotFound, status)
	for _, r := range [][2]string{{"GET", ""}, {"POST", "/acknowledge"}} {
		status, _ := i.call(petro, r[0], "/v1/alerts/"+id+r[1], nil)
		assert.Equal(t, http.StatusNotFound, status, r)
	}
	status, _ = i.call(petro, "POST", "/v1/alerts/"+id+"/close", object{"outcome": "no_action"})
	assert.Equal(t, http.StatusNotFound, status)

	status, found := i.call(petro, "POST", "/v1/searches/detections", lastDay(nil))
	require.Equal(t, http.StatusOK, status)
	assert.Empty(t, items(found), "a search without cameras covers only the user's own")
	status, _ = i.call(petro, "POST", "/v1/searches/detections", lastDay(object{"camera_ids": []string{i.north.String()}}))
	assert.Equal(t, http.StatusNotFound, status)
	status, _ = i.call(petro, "POST", "/v1/searches/similar-vehicles", lastDay(object{"detection_id": car.ID}))
	assert.Equal(t, http.StatusNotFound, status)
	status, _ = i.call(supervisor, "POST", "/v1/searches/similar-vehicles", lastDay(object{"detection_id": car.ID}))
	assert.Equal(t, http.StatusOK, status)
}

func TestSignIn(t *testing.T) {
	i := install(t)
	status, answer := i.call("", "POST", "/v1/sessions", object{"login": " Operator ", "password": password})
	require.Equal(t, http.StatusCreated, status)
	assert.Equal(t, object{"login": "operator", "role": "operator", "permissions": []any{"cameras.read", "alerts.read", "alerts.handle"}, "camera_groups": []any{"north"}}, answer["user"])
	token := answer["token"].(string)

	_, unknown := i.call("", "POST", "/v1/sessions", object{"login": "nobody", "password": password})
	for range 5 {
		status, wrong := i.call("", "POST", "/v1/sessions", object{"login": "analyst", "password": "wrong horse battery"})
		assert.Equal(t, http.StatusUnauthorized, status)
		assert.Equal(t, unknown, wrong, "the answer does not tell whether the login exists")
	}
	status, locked := i.call("", "POST", "/v1/sessions", object{"login": "analyst", "password": password})
	assert.Equal(t, http.StatusUnauthorized, status, "locked after five failures")
	assert.Equal(t, unknown, locked)

	status, _ = i.call(token, "DELETE", "/v1/sessions/current", nil)
	assert.Equal(t, http.StatusNoContent, status)
	status, _ = i.call(token, "GET", "/v1/sessions/current", nil)
	assert.Equal(t, http.StatusUnauthorized, status, "the token is dead after signing out")

	_, log := i.call(i.signIn("auditor"), "GET", "/v1/audit-records?action=session.sign_in_refused", nil)
	refused := map[any]int{}
	for _, record := range log["items"].([]any) {
		refused[record.(object)["actor"]]++
	}
	assert.Equal(t, map[any]int{"(unknown)": 1, "analyst": 6}, refused, "what was typed as a login may be a password")
}

func TestSearches(t *testing.T) {
	i := install(t)
	analyst := i.signIn("analyst")
	car := i.seen(i.north, 3*time.Hour, "AA1234BB", vector(1))
	again := i.seen(i.north, 2*time.Hour, "AA12348B", vector(1))
	other := i.seen(i.north, time.Hour, "KA9999KA", vector(2))
	i.seen(i.south, time.Hour, "AA1234BB", vector(1))

	search := func(body object) []string {
		t.Helper()
		status, answer := i.call(analyst, "POST", "/v1/searches/detections", lastDay(body))
		require.Equal(t, http.StatusOK, status, answer)
		var ids []string
		for _, item := range items(answer) {
			assert.Equal(t, "north 1", item["camera"].(object)["name"])
			ids = append(ids, item["id"].(string))
		}
		return ids
	}
	assert.Equal(t, []string{other.ID.String(), again.ID.String(), car.ID.String()}, search(nil))
	assert.Equal(t, []string{car.ID.String()}, search(object{"plate": object{"text": "аа 1234 вв", "match": "exact"}}))
	assert.Equal(t, []string{again.ID.String(), car.ID.String()}, search(object{"plate": object{"text": "AA1234BB", "match": "similar"}}))
	assert.Equal(t, []string{other.ID.String()}, search(object{"plate": object{"text": "*9999*", "match": "pattern"}}))
	assert.Empty(t, search(object{"colours": []string{"green"}}))

	var paged []string
	cursor := any(nil)
	for {
		body := lastDay(object{"limit": 2})
		if cursor != nil {
			body["cursor"] = cursor
		}
		_, answer := i.call(analyst, "POST", "/v1/searches/detections", body)
		for _, item := range items(answer) {
			paged = append(paged, item["id"].(string))
		}
		if cursor = answer["next_cursor"]; cursor == nil {
			break
		}
	}
	assert.Equal(t, search(nil), paged)

	status, answer := i.call(analyst, "POST", "/v1/searches/similar-vehicles", lastDay(object{"detection_id": car.ID}))
	require.Equal(t, http.StatusOK, status, answer)
	similar := items(answer)
	require.Len(t, similar, 2)
	assert.Equal(t, again.ID.String(), similar[0]["detection"].(object)["id"])
	assert.InDelta(t, 1, similar[0]["score"], 0.001)

	_, log := i.call(i.signIn("auditor"), "GET", "/v1/audit-records?actor=analyst&action=search.detections", nil)
	last := items(log)[len(items(log))-1]
	assert.Equal(t, "case 17-2026, stolen car", last["reason"])
	assert.EqualValues(t, 1, last["details"].(object)["cameras"])
}

func TestNothingIsSearchedWithoutAnAuditRecord(t *testing.T) {
	i := install(t)
	analyst := i.signIn("analyst")
	car := i.seen(i.north, time.Hour, "AA1234BB", vector(1))
	require.NoError(t, i.db.Exec(`REVOKE INSERT ON audit_records FROM cctv_api`))
	for path, body := range map[string]object{
		"/v1/searches/detections":       lastDay(nil),
		"/v1/searches/similar-vehicles": lastDay(object{"detection_id": car.ID}),
	} {
		status, answer := i.call(analyst, "POST", path, body)
		assert.Equal(t, http.StatusInternalServerError, status, path)
		assert.NotContains(t, answer, "items", path)
	}
}

func TestDatabasesAreAway(t *testing.T) {
	i := install(t)
	supervisor := i.signIn("supervisor")
	i.raiseAlert(supervisor, "AA1234BB", i.north)
	var err error
	i.deps.Events, err = clickhouse.Open(clickhouse.Config{Addr: "clickhouse.invalid:9000", Database: "none"})
	require.NoError(t, err)
	i.deps.Vectors, err = qdrant.Open(qdrant.Config{Host: "127.0.0.1", Port: 1, Collection: "none"})
	require.NoError(t, err)
	i.serve()

	for path, body := range map[string]object{
		"/v1/searches/detections":       lastDay(nil),
		"/v1/searches/similar-vehicles": lastDay(object{"detection_id": uuid.NewString()}),
	} {
		status, answer := i.call(supervisor, "POST", path, body)
		assert.Equal(t, http.StatusServiceUnavailable, status, "%s: %v", path, answer)
	}
	status, answer := i.call(supervisor, "GET", "/v1/alerts", nil)
	assert.Equal(t, http.StatusOK, status)
	assert.Len(t, items(answer), 1, "alerts do not need the search databases")

	i.deps.Store, err = postgres.Open(t.Context(), "postgres://nobody@127.0.0.1:1/none", "test")
	require.NoError(t, err)
	t.Cleanup(i.deps.Store.Close)
	i.serve()
	status, _ = i.call(supervisor, "GET", "/v1/alerts", nil)
	assert.Equal(t, http.StatusServiceUnavailable, status)
}

func TestRequestsOutsideTheContract(t *testing.T) {
	i := install(t)
	token := i.signIn("supervisor")
	for name, r := range map[string]struct {
		path string
		body object
	}{
		"a search without a reason":     {"/v1/searches/detections", object{"from": "2026-12-01T00:00:00Z", "to": "2026-12-02T00:00:00Z"}},
		"a reason of one word":          {"/v1/searches/detections", lastDay(object{"reason": "test"})},
		"an unknown colour":             {"/v1/searches/detections", lastDay(object{"colours": []string{"mauve"}})},
		"an unknown field":              {"/v1/searches/detections", lastDay(object{"user_id": "1"})},
		"a range of a year":             {"/v1/searches/detections", lastDay(object{"from": "2025-12-01T00:00:00Z"})},
		"a range backwards":             {"/v1/searches/detections", lastDay(object{"to": "2020-12-01T00:00:00Z"})},
		"a damaged cursor":              {"/v1/searches/detections", lastDay(object{"cursor": "xyz"})},
		"a pattern of nothing":          {"/v1/searches/detections", lastDay(object{"plate": object{"text": "**", "match": "pattern"}})},
		"a plate that is not one":       {"/v1/watch-entries", object{"plate": "ЖЖЖ", "reason": "stolen, case 17-2026", "priority": "high"}},
		"an entry that ended yesterday": {"/v1/watch-entries", object{"plate": "AA1234BB", "reason": "stolen, case 17-2026", "priority": "high", "expires_at": "2020-01-01T00:00:00Z"}},
	} {
		status, answer := i.call(token, "POST", r.path, r.body)
		assert.Equal(t, http.StatusBadRequest, status, "%s: %v", name, answer)
		assert.NotEmpty(t, answer["detail"], name)
	}
}

func TestAuditLogVerification(t *testing.T) {
	i := install(t)
	auditor := i.signIn("auditor")
	head, err := i.owner.AuditHead(t.Context())
	require.NoError(t, err)
	i.keepAuditHead()

	status, answer := i.call(auditor, "GET", "/v1/audit-records/verification", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, object{"valid": true, "records": float64(head.Seq + 1)}, answer)

	require.NoError(t, i.db.Exec(`ALTER TABLE audit_records DISABLE TRIGGER audit_records_only_grow`))
	require.NoError(t, i.db.Exec(`DELETE FROM audit_records WHERE seq > 3`))
	_, answer = i.call(auditor, "GET", "/v1/audit-records/verification", nil)
	assert.Equal(t, false, answer["valid"], "the records after the third were cut off and replaced: %v", answer)

	// The log grows on until it is longer than it was, and the service starts again in between.
	for range 2 {
		i.keepAuditHead()
		for range head.Seq {
			require.NoError(t, i.owner.RecordAudit(t.Context(), audit.Entry{Actor: "somebody", Action: audit.AuditRead}))
		}
	}
	_, answer = i.call(auditor, "GET", "/v1/audit-records/verification", nil)
	assert.Equal(t, false, answer["valid"], "it is not forgotten that records were cut off: %v", answer)
}

// keepAuditHead is what a service does about the audit log in the first moments after its start.
func (i *installation) keepAuditHead() {
	i.t.Helper()
	ctx, cancel := context.WithTimeout(i.t.Context(), 500*time.Millisecond)
	defer cancel()
	require.NoError(i.t, operator.KeepAuditHead(ctx, i.deps))
}

// follow opens the alert stream and returns its events.
func (i *installation) follow(token, lastEventID string) (events <-chan string, stop func()) {
	i.t.Helper()
	ctx, cancel := context.WithCancel(i.t.Context())
	req, err := http.NewRequestWithContext(ctx, "GET", i.url+"/v1/alerts/stream", nil)
	require.NoError(i.t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:bodyclose // closed when the events end, below
	require.NoError(i.t, err)
	require.Equal(i.t, http.StatusOK, resp.StatusCode)
	assert.Equal(i.t, "text/event-stream", resp.Header.Get("Content-Type"))
	out := make(chan string, 100)
	lines := bufio.NewReader(resp.Body)
	_, err = lines.ReadString('\n') // ": connected"
	require.NoError(i.t, err)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		var event []string
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			if line = strings.TrimRight(line, "\n"); line != "" {
				event = append(event, line)
			} else if len(event) > 0 {
				out <- strings.Join(event, "\n")
				event = nil
			}
		}
	}()
	return out, cancel
}

func next(t *testing.T, events <-chan string) (id string, a object) {
	t.Helper()
	select {
	case event := <-events:
		_, err := fmt.Sscanf(event, "id: %s\nevent: alert\n", &id)
		require.NoError(t, err, event)
		_, data, _ := strings.Cut(event, "data: ")
		require.NoError(t, json.Unmarshal([]byte(data), &a))
		return id, a
	case <-time.After(5 * time.Second):
		t.Fatal("no event came")
		return "", nil
	}
}

func TestAlertStream(t *testing.T) {
	i := install(t)
	supervisor, petro := i.signIn("supervisor"), i.signIn("petro")
	events, stop := i.follow(supervisor, "")
	foreign, _ := i.follow(petro, "")

	i.raiseAlert(supervisor, "AA1234BB", i.north)
	first, a := next(t, events)
	assert.Equal(t, "new", a["status"])
	assert.Equal(t, "AA1234BB", a["plate_watched"])
	status, _ := i.call(supervisor, "POST", "/v1/alerts/"+a["id"].(string)+"/acknowledge", nil)
	require.Equal(t, http.StatusOK, status)
	_, a = next(t, events)
	assert.Equal(t, "acknowledged", a["status"])
	assert.Equal(t, "supervisor", a["acknowledged_by"])

	stop()
	status, _ = i.call(supervisor, "POST", "/v1/alerts/"+a["id"].(string)+"/close", object{"outcome": "confirmed", "note": "patrol sent"})
	require.Equal(t, http.StatusOK, status)
	events, _ = i.follow(supervisor, first)
	_, a = next(t, events)
	assert.EqualValues(t, 3, a["version"], "what was missed comes after reconnecting, in its present state")

	i.raiseAlert(supervisor, "AA1234BB", i.south)
	_, a = next(t, foreign)
	assert.Equal(t, "south 1", a["camera"].(object)["name"], "the first thing petro hears of is his own camera")
}
