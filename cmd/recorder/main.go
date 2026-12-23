// Command recorder looks after the cameras of the recording server and keeps the video of every alert.
package main

import (
	"context"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/mediamtx"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/recorder"
	"github.com/lecorrr/cctv-platform/internal/sealed"
	"github.com/lecorrr/cctv-platform/internal/service"
	"github.com/lecorrr/cctv-platform/internal/videofiles"
)

type config struct {
	DatabaseURL string `env:"DATABASE_URL,required,unset"`
	NATS        bus.Config
	Media       mediamtx.Access
	ControlURL  string `env:"MEDIA_CONTROL_URL,required"`
	PlaybackURL string `env:"MEDIA_PLAYBACK_URL,required"`
	// What the addresses of the cameras are sealed with.
	CameraSecret string        `env:"CAMERA_SECRET,required,unset"`
	VideoFolder  string        `env:"VIDEO_FOLDER,required"`
	MaxAge       time.Duration `env:"RECORDINGS_MAX_AGE,required"`
}

func main() { service.Main("recorder", setup) }

func setup(s *service.Service, cfg config) error {
	key, err := sealed.NewKey(cfg.CameraSecret, sealed.Cameras)
	if err != nil {
		return err
	}
	files, err := videofiles.Open(cfg.VideoFolder)
	if err != nil {
		return err
	}
	store, err := postgres.Open(s.Context(), cfg.DatabaseURL, "recorder")
	if err != nil {
		return err
	}
	nc, err := bus.Connect(cfg.NATS, s.Log)
	if err != nil {
		return err
	}
	js, err := jetstream.New(nc)
	if err != nil {
		return err
	}
	control := mediamtx.NewControl(cfg.ControlURL, cfg.Media)
	videos := &recorder.Videos{
		Store: store, Recordings: mediamtx.NewRecordings(cfg.PlaybackURL, cfg.Media), Files: files, MaxAge: cfg.MaxAge, Log: s.Log,
	}
	promauto.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "video_folder_free_bytes", Help: "Room on the disk with the videos of alerts.",
	}, files.Free)
	promauto.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "video_folder_size_bytes", Help: "Size of the disk with the videos of alerts.",
	}, files.Size)
	s.Needs("nats", func(context.Context) error { return bus.Ping(nc) })
	s.Needs("postgres", store.Ready)
	s.Needs("mediamtx", control.Ping)

	alerts := bus.Worker[alert.Raised]{
		JetStream: js, Stream: bus.Alerts, Consumer: bus.KeepVideos, BatchSize: 100, MaxWait: 200 * time.Millisecond,
		Decode: alert.DecodeRaised, Handle: videos.Plan, Log: s.Log,
	}
	s.Go("cameras", recorder.NewCameras(store, control, key, s.Log).Run)
	s.Go("alerts", alerts.Run)
	s.Go("videos", videos.Run)
	return nil
}
