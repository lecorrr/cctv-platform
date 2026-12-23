// Command api serves operators, analysts and auditors: the API below /v1, and everywhere else the page that uses it.
package main

import (
	"context"
	"net/http"
	"net/netip"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/licence"
	"github.com/lecorrr/cctv-platform/internal/licensing"
	"github.com/lecorrr/cctv-platform/internal/mediamtx"
	"github.com/lecorrr/cctv-platform/internal/operator"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
	"github.com/lecorrr/cctv-platform/internal/relay"
	"github.com/lecorrr/cctv-platform/internal/service"
	"github.com/lecorrr/cctv-platform/internal/videofiles"
	"github.com/lecorrr/cctv-platform/web"
)

type config struct {
	Addr        string `env:"HTTP_ADDR" envDefault:":8080"`
	DatabaseURL string `env:"DATABASE_URL,required,unset"`
	NATS        bus.Config
	ClickHouse  clickhouse.Config
	Qdrant      qdrant.Config
	Media       mediamtx.Access
	PlaybackURL string `env:"MEDIA_PLAYBACK_URL,required"`
	VideoFolder string `env:"VIDEO_FOLDER,required"`
	// Networks of the reverse proxies in front of the API.
	TrustedProxies []netip.Prefix `env:"TRUSTED_PROXIES"`
}

func main() { service.Main("api", setup) }

func setup(s *service.Service, cfg config) error {
	store, err := postgres.Open(s.Context(), cfg.DatabaseURL, "api")
	if err != nil {
		return err
	}
	events, err := clickhouse.Open(cfg.ClickHouse)
	if err != nil {
		return err
	}
	vectors, err := qdrant.Open(cfg.Qdrant)
	if err != nil {
		return err
	}
	videos, err := videofiles.Open(cfg.VideoFolder)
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
	vendor, err := licence.VendorKeys()
	if err != nil {
		return err
	}
	standing := licensing.NewKeeper(store, vendor, s.Log)
	outbox := relay.New(store, js, s.Log)
	deps := operator.Dependencies{
		Store: store, Events: events, Vectors: vectors, NATS: nc, Stream: js, Announce: outbox.Wake,
		Videos: videos, Recordings: mediamtx.NewRecordings(cfg.PlaybackURL, cfg.Media), Licence: standing,
		TrustedProxies: cfg.TrustedProxies, Log: s.Log,
	}
	handler, err := operator.Handler(deps)
	if err != nil {
		return err
	}
	s.Needs("postgres", store.Ready)
	s.Needs("nats", func(context.Context) error { return bus.Ping(nc) })
	s.Go("licence", standing.Run)
	s.Go("outbox", outbox.Run)
	s.Go("audit head", func(ctx context.Context) error { return operator.KeepAuditHead(ctx, deps) })
	s.Go("backups", func(ctx context.Context) error { return operator.WatchBackups(ctx, deps) })
	mux := http.NewServeMux()
	mux.Handle("/v1/", handler)
	mux.Handle("/", web.Handler())
	return s.ServeHTTP("api", cfg.Addr, mux)
}
