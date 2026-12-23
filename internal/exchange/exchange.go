// Package exchange holds what a site and its centre tell each other. The centre owns the shared watchlist, a site owns
// its alerts, and each side only ever asks for what it does not have yet, so there is nothing to merge.
package exchange

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/gen/exchangev1"
)

// ErrStartOver means that the centre does not know what the site has from it: its database was restored from a backup
// and has lost what came later.
var ErrStartOver = errors.New("the centre does not know what this site has from it")

// Alert is an alert at a site on a plate that the centre looks for.
type Alert struct {
	ID           uuid.UUID
	Version      int
	WatchEntryID uuid.UUID
	CameraID     uuid.UUID
	CameraName   string
	PlateRead    string
	Lookalike    bool
	Status       alert.Status
	Sightings    int
	FirstSeenAt  time.Time
	LastSeenAt   time.Time

	// Who at the site took it or closed it last. Nil while nobody has.
	HandledBy *string
	HandledAt *time.Time
	Outcome   *alert.Outcome
	Note      string
}

// AlertVersion names one state of an alert.
type AlertVersion struct {
	ID      uuid.UUID
	Version int
}

func (a Alert) ToProto() *exchangev1.SiteAlert {
	msg := &exchangev1.SiteAlert{
		AlertId: a.ID.String(), Version: int32(a.Version), WatchEntryId: a.WatchEntryID.String(),
		CameraId: a.CameraID.String(), CameraName: a.CameraName, PlateRead: a.PlateRead,
		Match: alert.MatchToProto(a.Lookalike), Status: a.Status.ToProto(), Sightings: int32(a.Sightings),
		FirstSeenAt: timestamppb.New(a.FirstSeenAt), LastSeenAt: timestamppb.New(a.LastSeenAt), Note: a.Note,
	}
	if a.HandledBy != nil && a.HandledAt != nil {
		msg.HandledBy, msg.HandledAt = *a.HandledBy, timestamppb.New(*a.HandledAt)
	}
	if a.Outcome != nil {
		msg.Outcome = string(*a.Outcome)
	}
	return msg
}

func AlertFromProto(msg *exchangev1.SiteAlert) (Alert, error) {
	var p parser
	a := Alert{
		ID: p.id("alert_id", msg.GetAlertId()), Version: int(msg.GetVersion()),
		WatchEntryID: p.id("watch_entry_id", msg.GetWatchEntryId()), CameraID: p.id("camera_id", msg.GetCameraId()),
		CameraName: msg.GetCameraName(), PlateRead: msg.GetPlateRead(), Sightings: int(msg.GetSightings()),
		FirstSeenAt: p.time("first_seen_at", msg.GetFirstSeenAt()), LastSeenAt: p.time("last_seen_at", msg.GetLastSeenAt()),
		Note: msg.GetNote(),
	}
	var err error
	if a.Lookalike, err = alert.LookalikeFromProto(msg.GetMatch()); err != nil {
		p.fail("match", err)
	}
	if a.Status, err = alert.StatusFromProto(msg.GetStatus()); err != nil {
		p.fail("status", err)
	}
	if msg.GetHandledBy() != "" {
		a.HandledBy, a.HandledAt = new(msg.GetHandledBy()), new(p.time("handled_at", msg.GetHandledAt()))
	}
	if msg.GetOutcome() != "" {
		a.Outcome = new(alert.Outcome(msg.GetOutcome()))
	}
	return a, p.err
}

// Entry is an entry of the centre's watchlist, for all of its sites.
type Entry struct {
	ID uuid.UUID
	// Nil when the centre no longer looks for it.
	Watched *Watched
}

type Watched struct {
	Plate     string
	Reason    string
	Priority  alert.Priority
	AddedBy   string
	AddedAt   time.Time
	ExpiresAt *time.Time
}

func (e Entry) ToProto() *exchangev1.SharedEntry {
	msg := &exchangev1.SharedEntry{Id: e.ID.String()}
	if w := e.Watched; w != nil {
		msg.Watched = &exchangev1.WatchedPlate{
			Plate: w.Plate, Reason: w.Reason, Priority: w.Priority.ToProto(), AddedBy: w.AddedBy, AddedAt: timestamppb.New(w.AddedAt),
		}
		if w.ExpiresAt != nil {
			msg.Watched.ExpiresAt = timestamppb.New(*w.ExpiresAt)
		}
	}
	return msg
}

func EntryFromProto(msg *exchangev1.SharedEntry) (Entry, error) {
	var p parser
	e := Entry{ID: p.id("id", msg.GetId())}
	if w := msg.GetWatched(); w != nil {
		e.Watched = &Watched{Plate: w.GetPlate(), Reason: w.GetReason(), AddedBy: w.GetAddedBy(), AddedAt: p.time("added_at", w.GetAddedAt())}
		var err error
		if e.Watched.Priority, err = alert.PriorityFromProto(w.GetPriority()); err != nil {
			p.fail("priority", err)
		}
		if w.GetExpiresAt() != nil {
			e.Watched.ExpiresAt = new(p.time("expires_at", w.GetExpiresAt()))
		}
	}
	return e, p.err
}

// Status is how a site is doing, as it says itself.
type Status struct {
	SentAt          time.Time
	Version         string
	Cameras         int
	CamerasRecorded int
	// Those of the recorded ones that send no video now.
	CamerasOffline int
	Licence        string
	// Alerts that the centre has not confirmed.
	AlertsWaiting    int
	CertificateUntil time.Time
	// The newest record of the site's audit log, and the one that the centre asked to see again.
	AuditNewest, AuditShown audit.Head
}

func (s Status) ToProto() *exchangev1.ReportStatusRequest {
	return &exchangev1.ReportStatusRequest{
		SentAt: timestamppb.New(s.SentAt), Version: s.Version, Cameras: int32(s.Cameras), CamerasRecorded: int32(s.CamerasRecorded),
		CamerasOffline: int32(s.CamerasOffline),
		LicenceState:   s.Licence, AlertsWaiting: int32(s.AlertsWaiting), CertificateUntil: timestamppb.New(s.CertificateUntil),
		AuditNewest: RecordToProto(s.AuditNewest), AuditShown: RecordToProto(s.AuditShown),
	}
}

func StatusFromProto(msg *exchangev1.ReportStatusRequest) (Status, error) {
	var p parser
	s := Status{
		SentAt: p.time("sent_at", msg.GetSentAt()), Version: msg.GetVersion(),
		Cameras: int(msg.GetCameras()), CamerasRecorded: int(msg.GetCamerasRecorded()),
		CamerasOffline: int(msg.GetCamerasOffline()), Licence: msg.GetLicenceState(),
		AlertsWaiting: int(msg.GetAlertsWaiting()), CertificateUntil: p.time("certificate_until", msg.GetCertificateUntil()),
		AuditNewest: RecordFromProto(msg.GetAuditNewest()), AuditShown: RecordFromProto(msg.GetAuditShown()),
	}
	return s, p.err
}

// RecordToProto leaves an empty one out.
func RecordToProto(r audit.Head) *exchangev1.AuditRecord {
	if r.Seq == 0 {
		return nil
	}
	return &exchangev1.AuditRecord{Seq: r.Seq, Hash: r.Hash}
}

func RecordFromProto(msg *exchangev1.AuditRecord) audit.Head {
	return audit.Head{Seq: msg.GetSeq(), Hash: msg.GetHash()}
}

// parser keeps the first problem, so that a message can be read in one go.
type parser struct{ err error }

func (p *parser) fail(field string, err error) {
	if p.err == nil {
		p.err = fmt.Errorf("%s: %w", field, err)
	}
}

func (p *parser) id(field, text string) uuid.UUID {
	id, err := uuid.Parse(text)
	if err != nil {
		p.fail(field, err)
	}
	return id
}

func (p *parser) time(field string, t *timestamppb.Timestamp) time.Time {
	if err := t.CheckValid(); err != nil {
		p.fail(field, err)
	}
	return t.AsTime()
}
