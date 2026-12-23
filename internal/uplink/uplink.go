// Package uplink keeps this site in touch with its centre. The site opens the connection, so nothing outside has to
// reach it. It works on without the centre: what the centre has not heard yet stays in the database.
package uplink

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/licensing"
	"github.com/lecorrr/cctv-platform/internal/link"
	"github.com/lecorrr/cctv-platform/internal/pki"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/sealed"
)

const (
	// How often the site looks whether it has joined or left a centre.
	joinInterval = 3 * time.Second
	// How soon the site calls again after a failure.
	retryInterval = 5 * time.Second

	connectTimeout = 5 * time.Second
	reconnectWait  = 2 * time.Second
	// So that all sites do not come back in the same moment when their centre does.
	reconnectJitter = 3 * time.Second
	pingInterval    = 20 * time.Second
)

var (
	joined = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "uplink_joined", Help: "1 when this site belongs to a centre.",
	})
	connected = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "uplink_connected", Help: "1 while the centre answers.",
	})
	waiting = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "uplink_alerts_waiting", Help: "Alerts whose newest state the centre has not confirmed.",
	})
	certificateDays = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "uplink_certificate_days_left", Help: "Days until the site's certificate ends. It is renewed halfway.",
	})
)

type Uplink struct {
	Store *postgres.Store
	// Where the centre may search.
	Events  *clickhouse.Store
	Licence *licensing.Keeper
	// Opens the key of the site.
	Key *sealed.Key
	// The NATS of this site, which the centre does not reach.
	Bus *nats.Conn
	// How often the site calls when nothing has happened.
	Interval time.Duration
	Version  string
	Log      *slog.Logger
}

// KeyOwner is what the key of the site is sealed for.
const KeyOwner = "site"

// Run waits until this site joins a centre. Most never do, and then it connects to nothing.
func (u *Uplink) Run(ctx context.Context) error {
	last := ""
	for {
		site, err := u.Store.Uplink(ctx)
		if err == nil {
			joined.Set(1)
			err = u.stay(ctx, site)
			connected.Set(0)
		}
		problem := ""
		if errors.Is(err, postgres.ErrNotFound) {
			joined.Set(0)
		} else if err != nil {
			problem = err.Error()
		}
		if problem != "" && problem != last && ctx.Err() == nil {
			u.Log.Warn("no connection to the centre", "problem", problem)
			_ = u.Store.NoteContact(ctx, problem) // when the database is away, the log says so
		}
		last = problem
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(joinInterval):
		}
	}
}

// session is one connection to the centre.
type session struct {
	*Uplink
	site        postgres.Uplink
	key         ed25519.PrivateKey
	certificate *x509.Certificate
	centre      *nats.Conn
	// The record of this site's audit log that the centre wants to see next.
	auditSeq int64
	// There is a new certificate, which only a new connection can show.
	renewed bool
	// The centre has been asked since this was last set to false.
	asked bool

	mu sync.Mutex
	// Why the connection was lost, or why the last attempt to make one failed.
	lost error
}

// signal is a request to do something soon. Several of them in a row are one.
type signal chan struct{}

func newSignal() signal { return make(signal, 1) }

func (s signal) set() {
	select {
	case s <- struct{}{}:
	default:
	}
}

// stay returns when the context ends, or when the connection has to be made anew: the site has left the centre or has a
// new certificate.
func (u *Uplink) stay(ctx context.Context, site postgres.Uplink) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &session{Uplink: u, site: site}
	everything, alerts, watchlist := newSignal(), newSignal(), newSignal()
	if err := s.connect(everything); err != nil {
		return err
	}
	defer s.centre.Close()
	if err := link.AnswerCentre(ctx, s.centre, site.SiteID, link.Search, u.Log, s.search); err != nil {
		return err
	}
	if _, err := s.centre.Subscribe(link.WatchlistChanged, func(*nats.Msg) { watchlist.set() }); err != nil {
		return fmt.Errorf("listen to the centre: %w", err)
	}
	changes, err := u.Bus.Subscribe(alert.ChangeSubjects, func(*nats.Msg) { alerts.set() })
	if err != nil {
		return fmt.Errorf("listen for alerts: %w", err)
	}
	defer func() { _ = changes.Unsubscribe() }()

	look := time.NewTicker(joinInterval)
	defer look.Stop()
	next := time.NewTimer(u.Interval)
	defer next.Stop()
	everything.set()
	for {
		var err error
		s.asked = false
		select {
		case <-ctx.Done():
			return nil
		case <-look.C:
			if s.isOver(ctx) {
				return nil
			}
			continue
		case <-everything:
			next.Reset(u.Interval)
			err = s.round(ctx)
		case <-next.C:
			next.Reset(u.Interval)
			err = s.round(ctx)
		// These do not touch the timer. At a busy site they come so often that it would never run out.
		case <-alerts:
			err = s.reportAlerts(ctx, false)
		case <-watchlist:
			err = s.readWatchlist(ctx)
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			next.Reset(min(retryInterval, u.Interval))
		}
		if err != nil || s.asked {
			s.note(ctx, err)
		}
		if s.renewed {
			return nil
		}
	}
}

func (s *session) connect(ready signal) error {
	key, err := s.Key.Open(s.site.PrivateKey, KeyOwner)
	if err != nil {
		return fmt.Errorf("open the key of this site: %w", err)
	}
	s.key = ed25519.PrivateKey(key)
	host, _, err := net.SplitHostPort(s.site.Address)
	if err != nil {
		return fmt.Errorf("the address of the centre: %w", err)
	}
	config, certificate, err := pki.SiteConfig(s.key, s.site.Certificate, s.site.Authority, host)
	if err != nil {
		return err
	}
	s.certificate = certificate
	certificateDays.Set(time.Until(certificate.NotAfter).Hours() / 24)
	s.centre, err = nats.Connect("tls://"+s.site.Address,
		nats.Name(s.site.SiteName), nats.Secure(config), nats.TLSHandshakeFirst(), nats.IgnoreDiscoveredServers(),
		nats.CustomInboxPrefix(link.InboxPrefix(s.site.SiteID)),
		nats.Timeout(connectTimeout), nats.PingInterval(pingInterval), nats.MaxPingsOutstanding(2),
		// It never gives up, also not when the centre refuses: its database may be away.
		nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1), nats.IgnoreAuthErrorAbort(),
		nats.ReconnectWait(reconnectWait), nats.ReconnectJitter(reconnectJitter, reconnectJitter),
		// Nothing is kept for later while the connection is down. A question from before would come too late.
		nats.ReconnectBufSize(-1),
		nats.ConnectHandler(func(*nats.Conn) { ready.set() }),
		nats.ReconnectHandler(func(*nats.Conn) { ready.set() }),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) { s.setLost(err) }),
		nats.ReconnectErrHandler(func(_ *nats.Conn, err error) { s.setLost(err) }),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { s.setLost(err) }),
	)
	if err != nil {
		return fmt.Errorf("connect to the centre: %w", err)
	}
	return nil
}

func (s *session) setLost(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lost = err
}

// problem says for people what is wrong.
func (s *session) problem(err error) string {
	if err == nil {
		return ""
	}
	if s.centre.Status() != nats.CONNECTED {
		s.mu.Lock()
		if s.lost != nil {
			err = s.lost
		}
		s.mu.Unlock()
	}
	if op, ok := errors.AsType[*net.OpError](err); ok {
		return op.Op + ": " + op.Err.Error() // without the ports, which are others at every attempt
	}
	return err.Error()
}

// isOver tells whether the connection is no longer the one that the database describes.
func (s *session) isOver(ctx context.Context) bool {
	now, err := s.Store.Uplink(ctx)
	if errors.Is(err, postgres.ErrNotFound) {
		return true
	}
	return err == nil && (now.SiteID != s.site.SiteID || string(now.Certificate) != string(s.site.Certificate))
}

// note keeps for the administrator how it went.
func (s *session) note(ctx context.Context, err error) {
	problem := s.problem(err)
	if problem != s.site.Problem {
		if problem == "" {
			s.Log.Info("in touch with the centre", "address", s.site.Address)
		} else {
			s.Log.Warn("not in touch with the centre", "address", s.site.Address, "problem", problem)
		}
	}
	s.site.Problem = problem
	connected.Set(number(problem == ""))
	if err := s.Store.NoteContact(ctx, problem); err != nil && ctx.Err() == nil {
		s.Log.Warn("cannot note the contact with the centre", "error", err)
	}
}

func number(yes bool) float64 {
	if yes {
		return 1
	}
	return 0
}
