// Package alert holds an alert: a watched plate that a camera saw.
package alert

import (
	"fmt"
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
	return &eventsv1.AlertChanged{
		AlertId:      a.ID.String(),
		Version:      int32(a.Version),
		WatchEntryId: a.WatchEntryID.String(),
		CameraId:     a.CameraID.String(),
		PlateWatched: a.PlateWatched,
		PlateRead:    a.PlateRead,
		Match:        MatchToProto(a.Lookalike),
		Priority:     a.Priority.ToProto(),
		Status:       a.Status.ToProto(),
		Sightings:    int32(a.Sightings),
		FirstSeenAt:  timestamppb.New(a.FirstSeenAt),
		LastSeenAt:   timestamppb.New(a.LastSeenAt),
	}
}

var (
	statuses = map[Status]eventsv1.AlertStatus{
		New: eventsv1.AlertStatus_ALERT_STATUS_NEW, Acknowledged: eventsv1.AlertStatus_ALERT_STATUS_ACKNOWLEDGED,
		Closed: eventsv1.AlertStatus_ALERT_STATUS_CLOSED,
	}
	priorities = map[Priority]eventsv1.Priority{Normal: eventsv1.Priority_PRIORITY_NORMAL, High: eventsv1.Priority_PRIORITY_HIGH}
	// By whether the plate only looks alike.
	matches = map[bool]eventsv1.PlateMatch{false: eventsv1.PlateMatch_PLATE_MATCH_EXACT, true: eventsv1.PlateMatch_PLATE_MATCH_LOOKALIKE}
)

func (s Status) ToProto() eventsv1.AlertStatus { return statuses[s] }

func (p Priority) ToProto() eventsv1.Priority { return priorities[p] }

func MatchToProto(lookalike bool) eventsv1.PlateMatch { return matches[lookalike] }

func StatusFromProto(sent eventsv1.AlertStatus) (Status, error) { return fromProto(statuses, sent) }

func PriorityFromProto(sent eventsv1.Priority) (Priority, error) { return fromProto(priorities, sent) }

func LookalikeFromProto(sent eventsv1.PlateMatch) (bool, error) { return fromProto(matches, sent) }

// fromProto refuses a value that is missing, or that only a newer version knows.
func fromProto[K comparable, V interface {
	comparable
	fmt.Stringer
}](known map[K]V, sent V) (K, error) {
	for value, wire := range known {
		if wire == sent {
			return value, nil
		}
	}
	var none K
	return none, fmt.Errorf("unexpected value %s", sent)
}
