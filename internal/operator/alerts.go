package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
	"github.com/lecorrr/cctv-platform/internal/gen/operatorapi"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/search"
)

func (s *server) ListCameras(ctx context.Context, _ operatorapi.ListCamerasRequestObject) (operatorapi.ListCamerasResponseObject, error) {
	cameras, err := s.Store.VisibleCameras(ctx, callerFrom(ctx).user.ID)
	if err != nil {
		return nil, err
	}
	items := make([]operatorapi.Camera, len(cameras))
	for i, c := range cameras {
		items[i] = operatorapi.Camera{Id: c.ID, Name: c.Name, Group: c.Group}
	}
	return operatorapi.ListCameras200JSONResponse{Items: items}, nil
}

func (s *server) ListAlerts(ctx context.Context, req operatorapi.ListAlertsRequestObject) (operatorapi.ListAlertsResponseObject, error) {
	before, err := parseIDCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	filter := postgres.AlertFilter{Before: before, Limit: limitOf(req.Params.Limit)}
	if req.Params.Status != nil {
		filter.Status = alert.Status(*req.Params.Status)
	}
	alerts, err := s.Store.Alerts(ctx, callerFrom(ctx).user.ID, filter)
	if err != nil {
		return nil, err
	}
	answer := operatorapi.ListAlerts200JSONResponse{Items: make([]operatorapi.Alert, len(alerts))}
	for i, a := range alerts {
		answer.Items[i] = describeAlert(a)
	}
	if len(alerts) == filter.Limit {
		answer.NextCursor = new(alerts[len(alerts)-1].ID.String())
	}
	return answer, nil
}

func (s *server) GetAlert(ctx context.Context, req operatorapi.GetAlertRequestObject) (operatorapi.GetAlertResponseObject, error) {
	a, err := s.Store.Alert(ctx, callerFrom(ctx).user.ID, req.Id)
	return operatorapi.GetAlert200JSONResponse(describeAlert(a)), err
}

func (s *server) AcknowledgeAlert(ctx context.Context, req operatorapi.AcknowledgeAlertRequestObject) (operatorapi.AcknowledgeAlertResponseObject, error) {
	c := callerFrom(ctx)
	a, err := s.Store.AcknowledgeAlert(ctx, c.user, c.remoteIP, req.Id)
	if err != nil {
		return nil, err
	}
	s.Announce()
	return operatorapi.AcknowledgeAlert200JSONResponse(describeAlert(a)), nil
}

func (s *server) CloseAlert(ctx context.Context, req operatorapi.CloseAlertRequestObject) (operatorapi.CloseAlertResponseObject, error) {
	c := callerFrom(ctx)
	note := ""
	if req.Body.Note != nil {
		note = *req.Body.Note
	}
	a, err := s.Store.CloseAlert(ctx, c.user, c.remoteIP, req.Id, alert.Outcome(req.Body.Outcome), note)
	if err != nil {
		return nil, err
	}
	s.Announce()
	return operatorapi.CloseAlert200JSONResponse(describeAlert(a)), nil
}

func describeAlert(a alert.Alert) operatorapi.Alert {
	out := operatorapi.Alert{
		Id: a.ID, Version: a.Version, Status: operatorapi.AlertStatus(a.Status), Priority: operatorapi.Priority(a.Priority),
		Match: operatorapi.AlertMatchExact, PlateWatched: a.PlateWatched, PlateRead: a.PlateRead, Reason: a.Reason,
		Camera: operatorapi.CameraRef{Id: a.CameraID, Name: a.CameraName}, Sightings: a.Sightings,
		FirstSeenAt: a.FirstSeenAt.UTC(), LastSeenAt: a.LastSeenAt.UTC(),
		AcknowledgedBy: a.AcknowledgedBy, AcknowledgedAt: utc(a.AcknowledgedAt), ClosedBy: a.ClosedBy, ClosedAt: utc(a.ClosedAt),
		Outcome: (*operatorapi.AlertOutcome)(a.Outcome),
	}
	if a.Lookalike {
		out.Match = operatorapi.AlertMatchLookalike
	}
	if a.Note != "" {
		out.Note = &a.Note
	}
	return out
}

const (
	heartbeat    = 15 * time.Second
	writeTimeout = 10 * time.Second
)

// streamHandler sends alerts as they change. The id of an event is its place in the stream, so a client that
// reconnects with Last-Event-ID continues where it stopped, also at another instance of the API.
func (s *server) streamHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setOperation(w, "StreamAlerts")
		ctx, c := r.Context(), callerFrom(r.Context())
		if err := s.allow(ctx, "StreamAlerts"); err != nil {
			s.writeError(w, r, err)
			return
		}
		cfg := jetstream.OrderedConsumerConfig{FilterSubjects: []string{alert.Subjects}, DeliverPolicy: jetstream.DeliverNewPolicy}
		if last := r.Header.Get("Last-Event-ID"); last != "" {
			seq, err := strconv.ParseUint(last, 10, 64)
			if err != nil {
				s.writeError(w, r, fmt.Errorf("%w: Last-Event-ID is not from this stream", search.ErrInvalid))
				return
			}
			cfg.DeliverPolicy, cfg.OptStartSeq = jetstream.DeliverByStartSequencePolicy, seq+1
		}
		consumer, err := s.Stream.OrderedConsumer(ctx, bus.Alerts, cfg)
		if err != nil {
			s.writeError(w, r, fmt.Errorf("open the alert stream: %w", err))
			return
		}
		changes := make(chan jetstream.Msg, 64)
		consuming, err := consumer.Consume(func(msg jetstream.Msg) {
			select {
			case changes <- msg:
			case <-ctx.Done():
			}
		})
		if err != nil {
			s.writeError(w, r, fmt.Errorf("open the alert stream: %w", err))
			return
		}
		defer consuming.Stop()

		out := http.NewResponseController(w)
		send := func(text string) error {
			if err := out.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
				return err
			}
			if _, err := w.Write([]byte(text)); err != nil {
				return err
			}
			return out.Flush()
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		if err := send(": connected\n\n"); err != nil {
			return
		}
		beat := time.NewTicker(heartbeat)
		defer beat.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-beat.C:
				// The session may have ended meanwhile.
				if _, err := s.Store.SessionUser(ctx, c.token); err != nil {
					return
				}
				err = send(": still here\n\n")
			case msg := <-changes:
				var event string
				if event, err = s.alertEvent(ctx, c.user, msg); err == nil && event != "" {
					err = send(event)
				}
			}
			if err != nil {
				if ctx.Err() == nil {
					s.Log.Warn("an alert stream was cut", "user", c.user.Login, "error", err)
				}
				return
			}
		}
	})
}

// alertEvent returns nothing for an alert from a camera that the user may not see.
func (s *server) alertEvent(ctx context.Context, user postgres.User, msg jetstream.Msg) (string, error) {
	var changed eventsv1.AlertChanged
	if err := proto.Unmarshal(msg.Data(), &changed); err != nil {
		return "", fmt.Errorf("decode alert: %w", err)
	}
	id, err := uuid.Parse(changed.GetAlertId())
	if err != nil {
		return "", fmt.Errorf("decode alert: %w", err)
	}
	a, err := s.Store.Alert(ctx, user.ID, id)
	if errors.Is(err, postgres.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	meta, err := msg.Metadata()
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(describeAlert(a))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("id: %d\nevent: alert\ndata: %s\n\n", meta.Sequence.Stream, data), nil
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	return new(t.UTC())
}

func limitOf(limit *int) int {
	if limit == nil {
		return 50
	}
	return *limit
}

func parseIDCursor(cursor *string) (uuid.UUID, error) {
	if cursor == nil {
		return uuid.Nil, nil
	}
	id, err := uuid.Parse(*cursor)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: the cursor is damaged", search.ErrInvalid)
	}
	return id, nil
}
