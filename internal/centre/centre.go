// Package centre answers the sites of a centre. It never asks them for anything but the searches of its users: the
// sites open the connection, and each of them says what it wants to say.
package centre

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"google.golang.org/protobuf/proto"

	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/exchange"
	"github.com/lecorrr/cctv-platform/internal/gen/exchangev1"
	"github.com/lecorrr/cctv-platform/internal/link"
	"github.com/lecorrr/cctv-platform/internal/pki"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/sealed"
)

const (
	// How often an installation looks whether it was made a centre.
	idleInterval = 5 * time.Second
	// How long a removed site may stay connected.
	siteInterval = 5 * time.Second
	// How many changes of the watchlist fit into one answer.
	watchlistPage = 500
)

var (
	online = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "centre_site_online", Help: "1 for a site that has called within the last 90 seconds.",
	}, []string{"site"})
	brokenLog = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "centre_site_log_broken", Help: "1 for a site whose audit log is another one than the centre remembers.",
	}, []string{"site"})
	received = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "centre_site_alerts_total", Help: "States of alerts that the sites reported, by result: stored or refused.",
	}, []string{"result"})
)

type Centre struct {
	Store *postgres.Store
	// Opens the key of the authority.
	Key *sealed.Key
	// The NATS of this installation, which the sites do not reach.
	Bus *nats.Conn
	// Called after alerts were committed with messages in the outbox.
	Announce func()
	// Where the sites connect to.
	Addr string
	Log  *slog.Logger
}

// KeyOwner is what the key of the authority is sealed for.
const KeyOwner = "centre"

// Run waits until this installation is made a centre. Most never are, and then no port is open.
func (c *Centre) Run(ctx context.Context) error {
	for {
		made, err := c.Store.Centre(ctx)
		switch {
		case err == nil:
			return c.serve(ctx, made)
		case !errors.Is(err, postgres.ErrNotFound) && ctx.Err() == nil:
			c.Log.Warn("cannot look whether this is a centre", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(idleInterval):
		}
	}
}

func (c *Centre) serve(ctx context.Context, made postgres.Centre) error {
	authority, err := openAuthority(made, c.Key)
	if err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(made.Address)
	if err != nil {
		return fmt.Errorf("the address of the centre: %w", err)
	}
	config, err := authority.ServerConfig(host)
	if err != nil {
		return err
	}
	server, err := startServer(c.Store, config, c.Addr, c.Log)
	if err != nil {
		return err
	}
	defer server.stop()
	sites, err := server.connect()
	if err != nil {
		return fmt.Errorf("connect to the server for the sites: %w", err)
	}
	defer sites.Close()
	err = errors.Join(
		link.AnswerSites(ctx, sites, link.Status, c.Log, c.receiveStatus),
		link.AnswerSites(ctx, sites, link.Alerts, c.Log, c.receiveAlerts),
		link.AnswerSites(ctx, sites, link.Watchlist, c.Log, c.sendWatchlist),
		link.AnswerSites(ctx, sites, link.Certificate, c.Log, c.renewCertificate(authority)),
		link.Forward(ctx, c.Bus, sites, c.Log),
	)
	if err != nil {
		return err
	}
	changes, err := c.Bus.Subscribe(bus.WatchlistChanged, func(*nats.Msg) {
		if err := sites.Publish(link.WatchlistChanged, nil); err != nil {
			c.Log.Warn("cannot tell the sites that the watchlist changed", "error", err)
		}
	})
	if err != nil {
		return fmt.Errorf("listen for changes of the watchlist: %w", err)
	}
	defer func() { _ = changes.Unsubscribe() }()
	c.Log.Info("the sites can connect", "address", made.Address)
	c.watchSites(ctx, server)
	return nil
}

func openAuthority(made postgres.Centre, key *sealed.Key) (*pki.Authority, error) {
	private, err := key.Open(made.PrivateKey, KeyOwner)
	if err != nil {
		return nil, fmt.Errorf("open the key of the centre: %w", err)
	}
	return pki.OpenAuthority(made.Certificate, []byte(private))
}

// watchSites cuts off the sites that were removed and counts the others, until the context ends.
func (c *Centre) watchSites(ctx context.Context, server *siteServer) {
	for {
		sites, err := c.Store.Sites(ctx)
		if err == nil {
			keep := make(map[string]bool, len(sites))
			online.Reset()
			brokenLog.Reset()
			for _, s := range sites {
				keep[s.ID.String()] = true
				online.WithLabelValues(s.Name).Set(number(s.Online(time.Now())))
				brokenLog.WithLabelValues(s.Name).Set(number(s.AuditProblem != nil && *s.AuditProblem != ""))
			}
			err = server.keepOnly(keep)
		}
		if err != nil && ctx.Err() == nil {
			c.Log.Warn("cannot look after the sites", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(siteInterval):
		}
	}
}

func number(yes bool) float64 {
	if yes {
		return 1
	}
	return 0
}

func (c *Centre) receiveStatus(ctx context.Context, site uuid.UUID, msg *exchangev1.ReportStatusRequest) (proto.Message, error) {
	status, err := exchange.StatusFromProto(msg)
	if err != nil {
		return nil, link.Refuse(err)
	}
	seq, err := c.Store.StoreSiteStatus(ctx, site, time.Now(), status)
	if err != nil {
		return nil, refuseIfBad(err)
	}
	return &exchangev1.ReportStatusResponse{AuditSeq: seq}, nil
}

func (c *Centre) receiveAlerts(ctx context.Context, site uuid.UUID, msg *exchangev1.ReportAlertsRequest) (proto.Message, error) {
	var last *exchange.AlertVersion
	if l := msg.GetLastConfirmed(); l != nil {
		id, err := uuid.Parse(l.GetAlertId())
		if err != nil {
			return nil, link.Refuse(fmt.Errorf("last_confirmed: %w", err))
		}
		last = &exchange.AlertVersion{ID: id, Version: int(l.GetVersion())}
	}
	answer := &exchangev1.ReportAlertsResponse{}
	refuse := func(id, problem string) {
		received.WithLabelValues("refused").Inc()
		c.Log.Error("an alert of a site was refused", "site", site, "alert", id, "problem", problem)
		answer.Refused = append(answer.Refused, &exchangev1.RefusedAlert{AlertId: id, Problem: problem})
	}
	alerts := make([]exchange.Alert, 0, len(msg.GetAlerts()))
	for _, m := range msg.GetAlerts() {
		a, err := exchange.AlertFromProto(m)
		if err != nil {
			refuse(m.GetAlertId(), err.Error())
			continue
		}
		alerts = append(alerts, a)
	}
	refused, err := c.Store.StoreSiteAlerts(ctx, site, alerts, last)
	if errors.Is(err, exchange.ErrStartOver) {
		c.Log.Warn("this centre has lost alerts of a site, which sends them again", "site", site)
		return &exchangev1.ReportAlertsResponse{StartOver: true}, nil
	}
	if err != nil {
		return nil, err
	}
	for _, r := range refused {
		refuse(r.ID.String(), r.Problem)
	}
	if stored := len(alerts) - len(refused); stored > 0 {
		received.WithLabelValues("stored").Add(float64(stored))
		c.Announce()
	}
	return answer, nil
}

func (c *Centre) sendWatchlist(ctx context.Context, site uuid.UUID, msg *exchangev1.GetWatchlistRequest) (proto.Message, error) {
	entries, upTo, err := c.Store.SharedEntries(ctx, exchange.RecordFromProto(msg.GetAfter()), watchlistPage)
	if errors.Is(err, exchange.ErrStartOver) {
		c.Log.Warn("a site has the watchlist of another time, it gets the whole list", "site", site)
		return &exchangev1.GetWatchlistResponse{StartOver: true}, nil
	}
	if err != nil {
		return nil, err
	}
	answer := &exchangev1.GetWatchlistResponse{UpTo: exchange.RecordToProto(upTo), More: len(entries) == watchlistPage}
	for _, e := range entries {
		answer.Entries = append(answer.Entries, e.ToProto())
	}
	return answer, nil
}

func (c *Centre) renewCertificate(authority *pki.Authority) link.Handler[exchangev1.RenewCertificateRequest] {
	return func(ctx context.Context, site uuid.UUID, msg *exchangev1.RenewCertificateRequest) (proto.Message, error) {
		request, err := pki.ParseRequest(msg.GetCertificateRequest())
		if err != nil {
			return nil, link.Refuse(err)
		}
		owner, name, err := c.Store.SiteByKey(ctx, request.KeyHash())
		if errors.Is(err, postgres.ErrNotFound) || err == nil && owner != site {
			return nil, link.Refuse(errors.New("the request is for another key than the one of this site"))
		}
		if err != nil {
			return nil, err
		}
		certificate, err := authority.SignSite(request, name)
		if err != nil {
			return nil, err
		}
		c.Log.Info("a site has a new certificate", "site", site)
		return &exchangev1.RenewCertificateResponse{Certificate: certificate}, nil
	}
}

func refuseIfBad(err error) error {
	if errors.Is(err, postgres.ErrRefused) {
		return link.Refuse(err)
	}
	return err
}
