// Command camsim plays a device: it reports made-up vehicles from its cameras.
package main

import (
	"context"
	"net/http"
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
	// The ids of the device's cameras.
	Cameras  []uuid.UUID `env:"CAMERAS,required"`
	Rate     int         `env:"RATE" envDefault:"20"`
	Vehicles int         `env:"VEHICLES" envDefault:"5000"`
	Seed     uint64      `env:"SEED" envDefault:"1"`
}

const reportInterval = 250 * time.Millisecond

var sent = promauto.NewCounter(prometheus.CounterOpts{Name: "camsim_detections_total", Help: "Accepted detections."})

func main() { service.Main("camsim", setup) }

func setup(s *service.Service, cfg config) error {
	world := sim.NewWorld(cfg.Seed, cfg.Vehicles, cfg.Cameras)
	reporter := &sim.Reporter{URL: cfg.IngestURL, Key: cfg.DeviceKey, Client: &http.Client{Timeout: 10 * time.Second}}
	s.Go("traffic", func(ctx context.Context) error {
		tick := time.NewTicker(reportInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case now := <-tick.C:
				batch := make([]detection.Detection, 0, 1+cfg.Rate/4)
				for range max(1, cfg.Rate/int(time.Second/reportInterval)) {
					d, _ := world.Next(now, true)
					batch = append(batch, d)
				}
				rejected, err := reporter.Report(ctx, batch)
				if ctx.Err() != nil {
					return nil
				}
				if err != nil {
					return err
				}
				sent.Add(float64(len(batch) - rejected))
			}
		}
	})
	return nil
}
