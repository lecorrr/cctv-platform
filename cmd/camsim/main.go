// Command camsim plays a site: a device that reports made-up vehicles, and cameras that show them.
package main

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/service"
	"github.com/lecorrr/cctv-platform/internal/sim"
)

type config struct {
	IngestURL string `env:"INGEST_URL,required"`
	DeviceKey string `env:"DEVICE_KEY,required,unset"`
	// The ids of the device's cameras, in the order of sim.Cameras.
	Cameras  []uuid.UUID `env:"CAMERAS,required"`
	Rate     int         `env:"RATE" envDefault:"20"`
	Vehicles int         `env:"VEHICLES" envDefault:"5000"`
	// The same seed gives the same vehicles.
	Seed uint64 `env:"SEED" envDefault:"1"`

	// Without a password the cameras have no video.
	CameraPassword string `env:"CAMERA_PASSWORD,unset"`
	CameraAddr     string `env:"CAMERA_ADDR" envDefault:":8090"`
	RTSPHost       string `env:"RTSP_HOST" envDefault:"cameras:8554"`
}

const reportInterval = 250 * time.Millisecond

var sent = promauto.NewCounter(prometheus.CounterOpts{Name: "camsim_detections_total", Help: "Accepted detections."})

func main() {
	if len(os.Args) > 1 && os.Args[1] == "check-video" {
		if err := checkVideo(os.Args[2:], os.Stdin); err != nil {
			fmt.Fprintln(os.Stderr, "camsim:", err)
			os.Exit(1)
		}
		return
	}
	service.Main("camsim", setup)
}

func setup(s *service.Service, cfg config) error {
	t := &traffic{
		world:    sim.NewWorld(cfg.Seed, cfg.Vehicles, cfg.Cameras),
		reporter: &sim.Reporter{URL: cfg.IngestURL, Key: cfg.DeviceKey, Client: &http.Client{Timeout: 10 * time.Second}},
		perTick:  max(1, cfg.Rate/int(time.Second/reportInterval)),
		scenes:   map[uuid.UUID]*sim.Scene{},
	}
	t.world.Reshuffle(uint64(time.Now().UnixNano()))
	if cfg.CameraPassword != "" {
		if err := showVideo(s, cfg, t); err != nil {
			return err
		}
	}
	s.Go("traffic", t.run)
	return nil
}

func showVideo(s *service.Service, cfg config, t *traffic) error {
	site := sim.Cameras()
	if len(cfg.Cameras) != len(site) {
		return fmt.Errorf("CAMERAS has %d ids and the site %d cameras", len(cfg.Cameras), len(site))
	}
	cameras := &sim.VideoCameras{User: sim.CameraUser, Password: cfg.CameraPassword, RTSPHost: cfg.RTSPHost,
		Scenes: map[string]*sim.Scene{}, Names: map[string]string{}}
	for i, c := range site {
		if c.Stream == "" {
			continue
		}
		scene, err := sim.NewScene(c.Name)
		if err != nil {
			return err
		}
		t.scenes[cfg.Cameras[i]] = scene
		cameras.Scenes[c.Stream], cameras.Names[c.Stream] = scene, c.Name
	}
	_, port, err := net.SplitHostPort(cfg.CameraAddr)
	if err != nil {
		return fmt.Errorf("CAMERA_ADDR: %w", err)
	}
	s.Go("discovery", func(ctx context.Context) error { return cameras.AnswerDiscovery(ctx, port) })
	return s.ServeHTTP("cameras", cfg.CameraAddr, cameras.Handler())
}

type traffic struct {
	world    *sim.World
	reporter *sim.Reporter
	perTick  int
	scenes   map[uuid.UUID]*sim.Scene
	// Vehicles that are on the road and not at the camera yet.
	coming []detection.Detection
}

func (t *traffic) run(ctx context.Context) error {
	tick := time.NewTicker(reportInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-tick.C:
			t.drive(now)
			batch := t.arrived(now)
			if len(batch) == 0 {
				continue
			}
			rejected, err := t.reporter.Report(ctx, batch)
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				return err
			}
			sent.Add(float64(len(batch) - rejected))
		}
	}
}

// drive sends new vehicles off. The cameras show them on their way, so they are known before they are detected.
func (t *traffic) drive(now time.Time) {
	for range t.perTick {
		d, vehicle := t.world.Next(now.Add(sim.Lead), true)
		if scene, ok := t.scenes[d.CameraID]; ok {
			scene.Add(vehicle, d.SeenAt)
		}
		t.coming = append(t.coming, d)
	}
}

func (t *traffic) arrived(now time.Time) []detection.Detection {
	next, _ := slices.BinarySearchFunc(t.coming, now, func(d detection.Detection, now time.Time) int {
		return cmp.Compare(d.SeenAt.UnixNano(), now.UnixNano())
	})
	batch := slices.Clone(t.coming[:next])
	t.coming = slices.Delete(t.coming, 0, next)
	return batch
}
