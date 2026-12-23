// Command centre is what the sites of a centre connect to. At any other installation it waits and opens no port for
// them.
package main

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/centre"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/relay"
	"github.com/lecorrr/cctv-platform/internal/sealed"
	"github.com/lecorrr/cctv-platform/internal/service"
)

type config struct {
	DatabaseURL string `env:"DATABASE_URL,required,unset"`
	NATS        bus.Config
	// What the key of the centre is sealed with.
	Secret string `env:"EXCHANGE_SECRET,required,unset"`
	// Where the sites connect to.
	Addr string `env:"CENTRE_ADDR" envDefault:":4443"`
}

func main() { service.Main("centre", setup) }

func setup(s *service.Service, cfg config) error {
	key, err := sealed.NewKey(cfg.Secret, sealed.Exchange)
	if err != nil {
		return err
	}
	store, err := postgres.Open(s.Context(), cfg.DatabaseURL, "centre")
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
	c := &centre.Centre{Store: store, Key: key, Bus: nc, Announce: outbox.Wake, Addr: cfg.Addr, Log: s.Log}
	s.Needs("nats", func(context.Context) error { return bus.Ping(nc) })
	s.Needs("postgres", store.Ready)
	s.Go("outbox", outbox.Run)
	s.Go("sites", c.Run)
	return nil
}
