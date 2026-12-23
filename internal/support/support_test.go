package support_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/support"
)

func unpack(t *testing.T, archive io.Reader) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(archive)
	require.NoError(t, err)
	files := map[string]string{}
	for r := tar.NewReader(gz); ; {
		header, err := r.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		require.NoError(t, err)
		content, err := io.ReadAll(r)
		require.NoError(t, err)
		files[header.Name] = string(content)
	}
}

func TestAPartThatFailsDoesNotStopTheOthers(t *testing.T) {
	var archive bytes.Buffer
	p := support.New(&archive, "platform", time.Now())
	p.Add("good.txt", func(w io.Writer) error { _, err := io.WriteString(w, "good"); return err })
	p.Add("half.txt", func(w io.Writer) error {
		_, _ = io.WriteString(w, "half")
		return errors.New("PostgreSQL is\n\taway")
	})
	p.Add("nothing.txt", func(io.Writer) error { return errors.New("NATS is away") })
	p.Add("after.txt", func(w io.Writer) error { _, err := io.WriteString(w, "after"); return err })
	require.NoError(t, p.Close())
	assert.Equal(t, map[string]string{
		"platform/good.txt": "good", "platform/half.txt": "half", "platform/after.txt": "after",
		"platform/problems.txt": "half.txt: PostgreSQL is away\nnothing.txt: NATS is away\n",
	}, unpack(t, &archive))
	assert.Len(t, p.Problems(), 2)
}

func TestNoFileIsFromTheFuture(t *testing.T) {
	at := time.Date(2026, 12, 23, 4, 0, 0, 900_000_000, time.UTC)
	var archive bytes.Buffer
	p := support.New(&archive, "platform", at)
	p.Add("good.txt", func(w io.Writer) error { _, err := io.WriteString(w, "good"); return err })
	require.NoError(t, p.Close())
	gz, err := gzip.NewReader(&archive)
	require.NoError(t, err)
	file, err := tar.NewReader(gz).Next()
	require.NoError(t, err)
	assert.False(t, file.ModTime.After(at), "%s", file.ModTime)
}

type full struct{}

func (full) Write([]byte) (int, error) { return 0, errors.New("no space left") }

func TestAnArchiveThatCannotBeWritten(t *testing.T) {
	p := support.New(full{}, "platform", time.Now())
	p.Add("good.txt", func(w io.Writer) error { _, err := io.WriteString(w, "good"); return err })
	require.ErrorContains(t, p.Close(), "no space left")
}

func prometheus(t *testing.T, answers map[string]string) support.History {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, ok := answers[r.URL.Path+" "+r.URL.Query().Get("query")]
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			answer = `{"status": "error", "errorType": "bad_data", "error": "no answer for ` + r.URL.Path + `"}`
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	return support.History{URL: server.URL + "/", Client: server.Client()}
}

func TestTheHistoryOfAMetric(t *testing.T) {
	h := prometheus(t, map[string]string{
		"/api/v1/label/__name__/values ": `{"status": "success", "data": ["up"]}`,
		`/api/v1/query {__name__="up"}[3600s]`: `{"status": "success", "data": {"resultType": "matrix", "result": [
			{"metric": {"__name__": "up", "service": "api", "note": "a \"b\" \\ c\nd"}, "values": [[1766450000.5, "1"], [1766450015.5, "NaN"]]},
			{"metric": {"__name__": "up"}, "values": [[1766450000, "0"]]}]}}`,
	})
	names, err := h.Names(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"up"}, names)
	var text bytes.Buffer
	require.NoError(t, h.Write(t.Context(), &text, "up", time.Unix(1766450100, 0), time.Hour))
	assert.Equal(t, `up{note="a \"b\" \\ c\nd",service="api"} 1 1766450000.500
up{note="a \"b\" \\ c\nd",service="api"} NaN 1766450015.500
up 0 1766450000.000
`, text.String())
	require.ErrorContains(t, h.Write(t.Context(), &text, "down", time.Now(), time.Hour), "no answer for")
}

func TestFiringAlerts(t *testing.T) {
	h := prometheus(t, map[string]string{"/api/v1/alerts ": `{"status": "success", "data": {"alerts": [
		{"labels": {"alertname": "Later"}, "annotations": {"summary": "x"}, "state": "firing", "activeAt": "2026-12-23T10:00:00Z"},
		{"labels": {"alertname": "Soon"}, "annotations": {}, "state": "pending", "activeAt": "2026-12-23T08:00:00Z"},
		{"labels": {"alertname": "First"}, "annotations": {}, "state": "firing", "activeAt": "2026-12-23T09:00:00.5Z"}]}}`})
	firing, err := h.Firing(t.Context())
	require.NoError(t, err)
	require.Len(t, firing, 2)
	assert.Equal(t, "First", firing[0].Labels["alertname"])
	assert.Equal(t, "x", firing[1].Annotations["summary"])
}
