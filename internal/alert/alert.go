// Package alert holds an alert: a watched plate that a camera saw.
package alert

import (
	"strconv"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
)

type Status string

const (
	New          Status = "new"
	Acknowledged Status = "acknowledged"
	Closed       Status = "closed"
)

type Priority string

const (
	Normal Priority = "normal"
	High   Priority = "high"
)

type Outcome string

// A car that stays in view is reported again and again. Sightings by one camera with no longer gap than
// this belong to one alert.
const SameVisit = 5 * time.Minute

// Sighting is a detection that matched a watch entry.
type Sighting struct {
	DetectionID  uuid.UUID
	WatchEntryID uuid.UUID
	CameraID     uuid.UUID
	PlateRead    string
	Lookalike    bool
	SeenAt       time.Time
}

type Alert struct {
	ID           uuid.UUID
	Version      int
	Status       Status
	Priority     Priority
	Lookalike    bool
	WatchEntryID uuid.UUID
	PlateWatched string
	PlateRead    string
	Reason       string
	CameraID     uuid.UUID
	CameraName   string
	Sightings    int
	FirstSeenAt  time.Time
	LastSeenAt   time.Time

	AcknowledgedBy *string
	AcknowledgedAt *time.Time
	ClosedBy       *string
	ClosedAt       *time.Time
	Outcome        *Outcome
	Note           string

	// The video around it, see Video. Nil when the camera has none.
	VideoState  *VideoState
	VideoFrom   *time.Time
	VideoTo     *time.Time
	VideoFile   *string
	VideoSize   *int64
	VideoSHA256 []byte
}

const (
	// Subjects covers all alerts and their videos.
	Subjects = "alerts.v1.>"
	// ChangeSubjects covers the alerts alone.
	ChangeSubjects = "alerts.v1.*"
)

func (a Alert) Subject() string { return "alerts.v1." + a.CameraID.String() }

// MessageID names one state of the alert, so that a state published twice is delivered once.
func (a Alert) MessageID() string { return a.ID.String() + ":" + strconv.Itoa(a.Version) }

func (a Alert) ToProto() *eventsv1.AlertChanged {
	msg := &eventsv1.AlertChanged{
		AlertId:      a.ID.String(),
		Version:      int32(a.Version),
		WatchEntryId: a.WatchEntryID.String(),
		CameraId:     a.CameraID.String(),
		PlateWatched: a.PlateWatched,
		PlateRead:    a.PlateRead,
		Match:        eventsv1.PlateMatch_PLATE_MATCH_EXACT,
		Sightings:    int32(a.Sightings),
		FirstSeenAt:  timestamppb.New(a.FirstSeenAt),
		LastSeenAt:   timestamppb.New(a.LastSeenAt),
	}
	if a.Lookalike {
		msg.Match = eventsv1.PlateMatch_PLATE_MATCH_LOOKALIKE
	}
	switch a.Priority {
	case Normal:
		msg.Priority = eventsv1.Priority_PRIORITY_NORMAL
	case High:
		msg.Priority = eventsv1.Priority_PRIORITY_HIGH
	}
	switch a.Status {
	case New:
		msg.Status = eventsv1.AlertStatus_ALERT_STATUS_NEW
	case Acknowledged:
		msg.Status = eventsv1.AlertStatus_ALERT_STATUS_ACKNOWLEDGED
	case Closed:
		msg.Status = eventsv1.AlertStatus_ALERT_STATUS_CLOSED
	}
	return msg
}
