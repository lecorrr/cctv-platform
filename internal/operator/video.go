package operator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/gen/operatorapi"
	"github.com/lecorrr/cctv-platform/internal/mediamtx"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/search"
	"github.com/lecorrr/cctv-platform/internal/video"
)

var errNoVideo = errors.New("there is no video of that")

func (s *server) ListCameras(ctx context.Context, _ operatorapi.ListCamerasRequestObject) (operatorapi.ListCamerasResponseObject, error) {
	cameras, err := s.Store.VisibleCameras(ctx, callerFrom(ctx).user.ID)
	if err != nil {
		return nil, err
	}
	items := make([]operatorapi.Camera, len(cameras))
	for i, c := range cameras {
		items[i] = operatorapi.Camera{Id: c.ID, Name: c.Name, Group: c.Group, Video: describeVideo(c, time.Now())}
	}
	return operatorapi.ListCameras200JSONResponse{Items: items}, nil
}

func describeVideo(c postgres.Camera, now time.Time) *operatorapi.CameraVideo {
	if c.Online == nil {
		return nil
	}
	state, since := video.Judge(*c.Online, *c.Since, c.CheckedAt, now)
	return &operatorapi.CameraVideo{State: operatorapi.CameraVideoState(state), Since: since.UTC()}
}

// GetAlertVideo is recorded before the video is sent. The alert is the reason to watch it.
func (s *server) GetAlertVideo(ctx context.Context, req operatorapi.GetAlertVideoRequestObject) (operatorapi.GetAlertVideoResponseObject, error) {
	c := callerFrom(ctx)
	a, err := s.Store.Alert(ctx, c.user.ID, req.Id)
	if err != nil {
		return nil, err
	}
	if a.VideoFile == nil {
		return nil, errNoVideo
	}
	file, err := s.Videos.Open(*a.VideoFile)
	if err != nil {
		return nil, err
	}
	if err := s.Store.RecordAudit(ctx, audit.Entry{Actor: c.user.Login, Action: audit.VideoViewed, Object: a.ID.String(), RemoteIP: c.remoteIP}); err != nil {
		_ = file.Close()
		return nil, err
	}
	return operatorapi.GetAlertVideo200Videomp4Response{Body: file, ContentLength: *a.VideoSize}, nil
}

// recordedCamera returns the server's name of a camera that the user may see and that has video.
func (s *server) recordedCamera(ctx context.Context, id uuid.UUID) (string, error) {
	visible, err := s.Store.VisibleCameras(ctx, callerFrom(ctx).user.ID)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(visible, func(c postgres.Camera) bool { return c.ID == id })
	if i < 0 {
		return "", fmt.Errorf("%w: no camera %s", postgres.ErrNotFound, id)
	}
	if visible[i].Online == nil {
		return "", errNoVideo
	}
	return id.String(), nil
}

func (s *server) ListRecordings(ctx context.Context, req operatorapi.ListRecordingsRequestObject) (operatorapi.ListRecordingsResponseObject, error) {
	if err := search.CheckRange(req.Params.From, req.Params.To); err != nil {
		return nil, err
	}
	camera, err := s.recordedCamera(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	recorded, err := s.Recordings.List(ctx, camera, video.Span{From: req.Params.From, To: req.Params.To})
	if err != nil {
		return nil, err
	}
	answer := operatorapi.ListRecordings200JSONResponse{Items: make([]operatorapi.RecordedSpan, len(recorded))}
	for i, r := range recorded {
		answer.Items[i] = operatorapi.RecordedSpan{StartsAt: r.From.UTC(), EndsAt: r.To.UTC()}
	}
	return answer, nil
}

func (s *server) PlayRecording(ctx context.Context, req operatorapi.PlayRecordingRequestObject) (operatorapi.PlayRecordingResponseObject, error) {
	c := callerFrom(ctx)
	camera, err := s.recordedCamera(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	span := video.Span{From: req.Body.From, To: req.Body.From.Add(time.Duration(req.Body.Seconds) * time.Second)}
	err = s.Store.RecordAudit(ctx, audit.Entry{Actor: c.user.Login, Action: audit.RecordingPlayed, Object: camera, Reason: req.Body.Reason,
		Details: audit.Details("from", span.From.UTC(), "to", span.To.UTC()), RemoteIP: c.remoteIP})
	if err != nil {
		return nil, err
	}
	cut, err := s.Recordings.Cut(ctx, camera, span)
	if errors.Is(err, mediamtx.ErrNotFound) {
		return nil, errNoVideo
	}
	if err != nil {
		return nil, err
	}
	return operatorapi.PlayRecording200Videomp4Response{Body: cut}, nil
}
