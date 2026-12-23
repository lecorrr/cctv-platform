package exchange_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/exchange"
	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
)

var noon = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func fresh() exchange.Alert {
	return exchange.Alert{
		ID: uuid.New(), Version: 1, WatchEntryID: uuid.New(), CameraID: uuid.New(), CameraName: "Міст, північ", PlateRead: "AA1234BB",
		Status: alert.New, Sightings: 1, FirstSeenAt: noon, LastSeenAt: noon,
	}
}

func TestAnAlertArrivesAsItWasSent(t *testing.T) {
	closed := fresh()
	closed.Version, closed.Lookalike, closed.Status, closed.Note = 7, true, alert.Closed, "передано патрулю"
	closed.HandledBy, closed.HandledAt, closed.Outcome = new("petro"), new(noon.Add(time.Minute)), new(alert.Outcome("confirmed"))
	for _, sent := range []exchange.Alert{fresh(), closed} {
		got, err := exchange.AlertFromProto(sent.ToProto())
		require.NoError(t, err)
		assert.Equal(t, sent, got)
	}
}

func TestAnEntryArrivesAsItWasSent(t *testing.T) {
	watched := exchange.Watched{Plate: "AA1234BB", Reason: "викрадено, справа 17", Priority: alert.High, AddedBy: "olena", AddedAt: noon}
	ends := watched
	ends.ExpiresAt = new(noon.Add(time.Hour))
	for _, sent := range []exchange.Entry{{ID: uuid.New()}, {ID: uuid.New(), Watched: &watched}, {ID: uuid.New(), Watched: &ends}} {
		got, err := exchange.EntryFromProto(sent.ToProto())
		require.NoError(t, err)
		assert.Equal(t, sent, got)
	}
}

func TestAStatusArrivesAsItWasSent(t *testing.T) {
	first := exchange.Status{SentAt: noon, Version: "v0.4.0", Cameras: 12, CamerasRecorded: 3, CamerasOffline: 1, Licence: "valid", AlertsWaiting: 2,
		CertificateUntil: noon.AddDate(1, 0, 0), AuditNewest: audit.Head{Seq: 5, Hash: []byte("hash")}}
	next := first
	next.AuditShown = audit.Head{Seq: 3, Hash: []byte("earlier")}
	for _, sent := range []exchange.Status{first, next} {
		got, err := exchange.StatusFromProto(sent.ToProto())
		require.NoError(t, err)
		assert.Equal(t, sent, got)
	}
}

// The other side may be broken, newer or not what it says it is.
func TestABadMessageNamesItsField(t *testing.T) {
	bad := fresh().ToProto()
	bad.AlertId = "17"
	_, err := exchange.AlertFromProto(bad)
	require.ErrorContains(t, err, "alert_id")

	bad = fresh().ToProto()
	bad.Status = eventsv1.AlertStatus(99)
	_, err = exchange.AlertFromProto(bad)
	require.ErrorContains(t, err, "status")

	bad = fresh().ToProto()
	bad.Match = eventsv1.PlateMatch_PLATE_MATCH_UNSPECIFIED
	_, err = exchange.AlertFromProto(bad)
	require.ErrorContains(t, err, "match")

	bad = fresh().ToProto()
	bad.HandledBy = "petro"
	_, err = exchange.AlertFromProto(bad)
	require.ErrorContains(t, err, "handled_at")

	entry := exchange.Entry{ID: uuid.New(), Watched: &exchange.Watched{Plate: "AA1234BB", Priority: alert.High, AddedAt: noon}}.ToProto()
	entry.Watched.Priority = eventsv1.Priority_PRIORITY_UNSPECIFIED
	_, err = exchange.EntryFromProto(entry)
	require.ErrorContains(t, err, "priority")

	_, err = exchange.StatusFromProto(nil)
	require.ErrorContains(t, err, "sent_at")
}
