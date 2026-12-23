// Command uplink connects this site to its centre. At a site without one it waits and connects to nothing.
package main

import (
	"context"
	"time"

	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/licence"
	"github.com/lecorrr/cctv-platform/internal/licensing"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/sealed"
	"github.com/lecorrr/cctv-platform/internal/service"
	"github.com/lecorrr/cctv-platform/internal/uplink"
)

type config struct {
	DatabaseURL string `env:"DATABASE_URL,required,unset"`
	NATS        bus.Config
	// The centre may search the detections.
	ClickHouse clickhouse.Config
	// What the key of the site is sealed with.
	Secret string `env:"EXCHANGE_SECRET,required,unset"`
	// How often the site calls when nothing has happened. After three times this it counts as offline.
	Interval time.Duration `env:"UPLINK_INTERVAL" envDefault:"30s"`
}

func main() { service.Main("uplink", setup) }

func setup(s *service.Service, cfg config) error {
	key, err := sealed.NewKey(cfg.Secret, sealed.Exchange)
	if err != nil {
		return err
	}
	store, err := postgres.Open(s.Context(), cfg.DatabaseURL, "uplink")
	if err != nil {
		return err
	}
	events, err := clickhouse.Open(cfg.ClickHouse)
	if err != nil {
		return err
	}
	nc, err := bus.Connect(cfg.NATS, s.Log)
	if err != nil {
		return err
	}
	vendor, err := licence.VendorKeys()
	if err != nil {
		return err
	}
	standing := licensing.NewKeeper(store, vendor, s.Log)
	u := &uplink.Uplink{
		Store: store, Events: events, Licence: standing, Key: key, Bus: nc, Interval: cfg.Interval, Version: service.Version, Log: s.Log,
	}
	s.Needs("nats", func(context.Context) error { return bus.Ping(nc) })
	s.Needs("postgres", store.Ready)
	s.Go("licence", standing.Run)
	s.Go("centre", u.Run)
	return nil
}
