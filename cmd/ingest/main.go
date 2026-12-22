// Command ingest takes detections from cameras and analytics servers.
package main

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/ingest"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/service"
)

type config struct {
	Addr        string `env:"HTTP_ADDR" envDefault:":8080"`
	DatabaseURL string `env:"DATABASE_URL,required,unset"`
	NATS        bus.Config
}

func main() { service.Main("ingest", setup) }

func setup(s *service.Service, cfg config) error {
	store, err := postgres.Open(s.Context(), cfg.DatabaseURL, "ingest")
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
	devices := ingest.NewDevices(store.ActiveDevices, s.Log)
	s.Needs("nats", func(context.Context) error { return bus.Ping(nc) })
	s.Needs("devices", devices.Ready)
	s.Go("devices", devices.Run)
	s.ServeHTTP("api", cfg.Addr, ingest.Handler(devices, js, s.Log))
	return nil
}
