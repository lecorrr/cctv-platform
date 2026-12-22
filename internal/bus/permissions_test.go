package bus_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/testenv"
)

func TestServicesCannotLeaveTheirRole(t *testing.T) {
	n := testenv.StartNATS(t)
	n.Setup()
	for name, forbidden := range map[string]struct{ user, subject string }{
		"ingest forges an alert":         {"ingest", "alerts.v1.x"},
		"ingest deletes the stream":      {"ingest", "$JS.API.STREAM.DELETE.DETECTIONS"},
		"indexer reports detections":     {"indexer", "detections.v1.vehicle.x"},
		"alerter takes another consumer": {"alerter", "$JS.API.CONSUMER.MSG.NEXT.DETECTIONS.index-events"},
		"recorder forges an alert":       {"recorder", "alerts.v1.x"},
		"recorder reads detections":      {"recorder", "$JS.API.CONSUMER.MSG.NEXT.DETECTIONS.raise-alerts"},
		"api reports detections":         {"api", "detections.v1.vehicle.x"},
		"api deletes audit heads":        {"api", "$JS.API.STREAM.PURGE.AUDIT_HEADS"},
	} {
		t.Run(name, func(t *testing.T) {
			nc, _ := n.Connect(forbidden.user)
			require.NoError(t, nc.Publish(forbidden.subject, nil))
			require.NoError(t, nc.Flush())
			assert.Eventually(t, func() bool { return nc.LastError() != nil }, 2*time.Second, 10*time.Millisecond)
			assert.ErrorContains(t, nc.LastError(), "Permissions Violation")
		})
	}
}

func TestAuditHeadIsKept(t *testing.T) {
	n := testenv.StartNATS(t)
	n.Setup()
	_, js := n.Connect("api")
	head, err := bus.LastAuditHead(t.Context(), js)
	require.NoError(t, err)
	assert.Equal(t, audit.Head{}, head)

	want := audit.Head{Seq: 42, Hash: []byte("newest")}
	require.NoError(t, bus.PublishAuditHead(t.Context(), js, audit.Head{Seq: 41, Hash: []byte("older")}))
	require.NoError(t, bus.PublishAuditHead(t.Context(), js, want))
	head, err = bus.LastAuditHead(t.Context(), js)
	require.NoError(t, err)
	assert.Equal(t, want, head)
}

func TestPublishFailsWhileNATSIsAway(t *testing.T) {
	n := testenv.StartNATS(t)
	n.Setup()
	_, js := n.Connect("ingest")
	n.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	require.Error(t, bus.Publish(ctx, js, []bus.Message{{Subject: subject, ID: "1", Data: []byte("x")}}))
	n.Start()
}
