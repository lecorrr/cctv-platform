package alert

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
)

type VideoState string

const (
	// VideoPending lasts until the time after the sighting is over.
	VideoPending VideoState = "pending"
	VideoStored  VideoState = "stored"
	// VideoMissing means that the camera was not recorded at that time.
	VideoMissing VideoState = "missing"
)

// Video is what a camera recorded around an alert.
type Video struct {
	AlertID  uuid.UUID
	CameraID uuid.UUID
	State    VideoState
	From, To time.Time

	// Only of a stored one.
	File   string
	Size   int64
	SHA256 []byte
}

const videoSuffix = ".video"

func (v Video) Subject() string { return "alerts.v1." + v.CameraID.String() + videoSuffix }

func (v Video) MessageID() string { return v.AlertID.String() + ":video" }

func (v Video) ToProto() *eventsv1.AlertVideo {
	msg := &eventsv1.AlertVideo{
		AlertId: v.AlertID.String(), CameraId: v.CameraID.String(), State: eventsv1.VideoState_VIDEO_STATE_MISSING,
		StartsAt: timestamppb.New(v.From), EndsAt: timestamppb.New(v.To), SizeBytes: v.Size, Sha256: v.SHA256,
	}
	if v.State == VideoStored {
		msg.State = eventsv1.VideoState_VIDEO_STATE_STORED
	}
	return msg
}

// ChangedID returns the alert that a message on Subjects is about, whether itself or its video changed.
func ChangedID(subject string, data []byte) (uuid.UUID, error) {
	var msg interface {
		proto.Message
		GetAlertId() string
	} = &eventsv1.AlertChanged{}
	if strings.HasSuffix(subject, videoSuffix) {
		msg = &eventsv1.AlertVideo{}
	}
	if err := proto.Unmarshal(data, msg); err != nil {
		return uuid.Nil, fmt.Errorf("decode alert: %w", err)
	}
	id, err := uuid.Parse(msg.GetAlertId())
	if err != nil {
		return uuid.Nil, fmt.Errorf("decode alert: %w", err)
	}
	return id, nil
}

// Raised is a new alert as far as its video needs it.
type Raised struct {
	ID       uuid.UUID
	CameraID uuid.UUID
	SeenAt   time.Time
}

func DecodeRaised(data []byte) (Raised, error) {
	var msg eventsv1.AlertChanged
	if err := proto.Unmarshal(data, &msg); err != nil {
		return Raised{}, err
	}
	id, err := uuid.Parse(msg.GetAlertId())
	if err != nil {
		return Raised{}, fmt.Errorf("alert_id: %w", err)
	}
	camera, err := uuid.Parse(msg.GetCameraId())
	if err != nil {
		return Raised{}, fmt.Errorf("camera_id: %w", err)
	}
	if err := msg.GetFirstSeenAt().CheckValid(); err != nil {
		return Raised{}, fmt.Errorf("first_seen_at: %w", err)
	}
	return Raised{ID: id, CameraID: camera, SeenAt: msg.GetFirstSeenAt().AsTime()}, nil
}
