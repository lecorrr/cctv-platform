// Command alerter compares every plate read with the watchlist.
package main

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/lecorrr/cctv-platform/internal/alerter"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/relay"
	"github.com/lecorrr/cctv-platform/internal/service"
)

type config struct {
	DatabaseURL string `env:"DATABASE_URL,required,unset"`
	NATS        bus.Config
}

func main() { service.Main("alerter", setup) }

func setup(s *service.Service, cfg config) error {
	store, err := postgres.Open(s.Context(), cfg.DatabaseURL, "alerter")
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
	outbox := relay.New(store, js, s.Log)
	alerts := alerter.New(store, outbox.Wake, s.Log)
	if _, err := nc.Subscribe(bus.WatchlistChanged, func(*nats.Msg) { alerts.Reload() }); err != nil {
		return fmt.Errorf("subscribe to watchlist changes: %w", err)
	}
	s.Needs("nats", func(context.Context) error { return bus.Ping(nc) })
	s.Needs("postgres", store.Ready)
	s.Needs("watchlist", alerts.Ready)

	worker := bus.Worker[detection.Detection]{
		JetStream: js, Stream: bus.Detections, Consumer: bus.RaiseAlerts, BatchSize: 500, MaxWait: 50 * time.Millisecond,
		Decode: detection.Decode, Handle: alerts.Handle, Log: s.Log,
	}
	s.Go("outbox", outbox.Run)
	s.Go("watchlist", alerts.KeepWatchlist)
	s.Go("alerts", worker.Run)
	return nil
}
