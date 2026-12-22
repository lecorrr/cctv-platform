package recorder

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/mediamtx"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/video"
	"github.com/lecorrr/cctv-platform/internal/videofiles"
)

const (
	cutInterval = time.Second
	// Shorter than the time after which a video is offered again, so that two never write the same file.
	cutTimeout = 25 * time.Second
	atATime    = 10
)

var finished = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "alert_videos_total", Help: "Videos of alerts, by state: stored or missing.",
}, []string{"state"})

// Videos cuts the time around each alert out of the recording. The recording is deleted after some days, the cut is not.
type Videos struct {
	Store      *postgres.Store
	Recordings *mediamtx.Recordings
	Files      *videofiles.Dir
	// How long the server keeps what it recorded.
	MaxAge time.Duration
	Log    *slog.Logger
}

// Plan handles new alerts from the stream. Later changes of an alert plan nothing new.
func (v *Videos) Plan(ctx context.Context, alerts []alert.Raised) error {
	err := v.Store.PlanVideos(ctx, alerts)
	if errors.Is(err, postgres.ErrRefused) {
		return bus.Permanent(err)
	}
	return err
}

func (v *Videos) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		due, err := v.Store.TakeDueVideos(ctx, atATime)
		if err != nil && ctx.Err() == nil {
			v.Log.Warn("cannot look for due videos", "error", err)
		}
		for _, wanted := range due {
			if err := v.keep(ctx, wanted); err != nil && ctx.Err() == nil {
				v.Log.Warn("a video has to wait", "alert", wanted.AlertID, "error", err)
			}
		}
		if len(due) < atATime {
			sleep(ctx, cutInterval)
		}
	}
	return nil
}

// keep stores a video as soon as the recording has all of it. After a while it takes what there is.
func (v *Videos) keep(ctx context.Context, wanted alert.Video) error {
	ctx, cancel := context.WithTimeout(ctx, cutTimeout)
	defer cancel()
	span := video.Span{From: wanted.From, To: wanted.To}
	recorded, err := v.Recordings.List(ctx, wanted.CameraID.String(), span)
	if err != nil {
		if time.Since(span.To) > v.MaxAge {
			return v.finish(ctx, wanted, alert.VideoMissing) // by now the recording is deleted
		}
		return err
	}
	piece, found := video.Pick(recorded, span)
	switch {
	case found && (piece.Covers(span) || span.Settled(time.Now())):
	case span.Settled(time.Now()):
		return v.finish(ctx, wanted, alert.VideoMissing)
	default:
		v.Log.Info("the recording for a video is not complete yet", "alert", wanted.AlertID)
		return nil
	}

	cut, err := v.Recordings.Cut(ctx, wanted.CameraID.String(), piece)
	if err != nil {
		return err
	}
	defer cut.Close()
	wanted.File = videofiles.Name(wanted.AlertID, span.From)
	saved, err := v.Files.Save(wanted.File, cut)
	if err != nil {
		return err
	}
	wanted.From, wanted.To = piece.From, piece.From.Add(saved.Length)
	wanted.Size, wanted.SHA256 = saved.Size, saved.SHA256
	return v.finish(ctx, wanted, alert.VideoStored)
}

func (v *Videos) finish(ctx context.Context, done alert.Video, state alert.VideoState) error {
	done.State = state
	if err := v.Store.FinishVideo(ctx, done); err != nil {
		return fmt.Errorf("the video is %s: %w", state, err)
	}
	finished.WithLabelValues(string(state)).Inc()
	return nil
}
