package centre

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/lecorrr/cctv-platform/internal/link"
	"github.com/lecorrr/cctv-platform/internal/pki"
	"github.com/lecorrr/cctv-platform/internal/postgres"
)

const (
	maxConnections = 1000
	maxMessage     = 1 << 20
	lookupTimeout  = 3 * time.Second
	startTimeout   = 10 * time.Second
	// How long it takes to notice that a site is gone without a word: twice this.
	pingInterval = 20 * time.Second
)

// siteServer is a NATS server inside this process that only the sites connect to. It stores nothing, and nothing leads
// from it to the NATS of the centre but the few subjects that this package answers.
type siteServer struct {
	nats  *server.Server
	store *postgres.Store
	// Known to this process alone. It is how its own connection is told from others.
	token string
	log   *slog.Logger
}

func startServer(store *postgres.Store, config *tls.Config, addr string, log *slog.Logger) (*siteServer, error) {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("the address for the sites: %w", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return nil, fmt.Errorf("the address for the sites: %w", err)
	}
	s := &siteServer{store: store, token: rand.Text(), log: log}
	s.nats, err = server.NewServer(&server.Options{
		ServerName: "centre", Host: host, Port: port,
		// Nothing is said before the handshake, so a stranger does not learn what listens here.
		TLSConfig: config, TLSHandshakeFirst: true, TLSTimeout: 5, AuthTimeout: 10,
		CustomClientAuthentication: s,
		MaxConn:                    maxConnections, MaxPayload: maxMessage, PingInterval: pingInterval, MaxPingsOut: 2,
		NoSigs: true,
	})
	if err != nil {
		return nil, fmt.Errorf("the server for the sites: %w", err)
	}
	s.nats.SetLogger(serverLog{log}, false, false)
	s.nats.Start()
	if !s.nats.ReadyForConnections(startTimeout) {
		s.nats.Shutdown()
		return nil, fmt.Errorf("the server for the sites does not listen on %s", addr)
	}
	return s, nil
}

func (s *siteServer) stop() {
	s.nats.Shutdown()
	s.nats.WaitForShutdown()
}

// connect returns the connection of this process, which may do everything.
func (s *siteServer) connect() (*nats.Conn, error) {
	return nats.Connect("", nats.InProcessServer(s.nats), nats.Name("centre"), nats.Token(s.token), nats.MaxReconnects(-1))
}

const ourselves = "centre"

// Check lets a connection in. TLS has made sure that the other side has a key that our authority signed; this finds the
// site that it belongs to and gives it its own subjects.
func (s *siteServer) Check(c server.ClientAuthentication) bool {
	state := c.GetTLSConnectionState()
	if state == nil { // only a connection inside this process gets here without TLS
		if subtle.ConstantTimeCompare([]byte(c.GetOpts().Token), []byte(s.token)) != 1 {
			return false
		}
		c.RegisterUser(&server.User{Username: ourselves})
		return true
	}
	if len(state.PeerCertificates) == 0 {
		return false
	}
	certificate := state.PeerCertificates[0]
	ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
	defer cancel()
	site, _, err := s.store.SiteByKey(ctx, pki.KeyHash(certificate))
	if err != nil {
		s.log.Warn("a site is not let in", "certificate", certificate.Subject.CommonName, "address", c.RemoteAddress(), "error", err)
		return false
	}
	c.RegisterUser(&server.User{
		Username: site.String(),
		Permissions: &server.Permissions{
			Publish: &server.SubjectPermission{Allow: []string{
				link.SubjectOf(site, link.Status), link.SubjectOf(site, link.Alerts), link.SubjectOf(site, link.Watchlist), link.SubjectOf(site, link.Certificate),
			}},
			Subscribe: &server.SubjectPermission{Allow: []string{
				link.InboxPrefix(site) + ".>", link.SubjectOf(site, link.Search), link.WatchlistChanged,
			}},
			// To answer a search, and nothing else.
			Response: &server.ResponsePermission{MaxMsgs: 1, Expires: link.SearchTimeout},
		},
		ConnectionDeadline: certificate.NotAfter,
	})
	return true
}

// keepOnly cuts the connections of sites that are not among the given ones.
func (s *siteServer) keepOnly(sites map[string]bool) error {
	open, err := s.nats.Connz(&server.ConnzOptions{Username: true, Limit: maxConnections})
	if err != nil {
		return fmt.Errorf("list the connections: %w", err)
	}
	var problems []error
	for _, c := range open.Conns {
		if c.AuthorizedUser == ourselves || sites[c.AuthorizedUser] {
			continue
		}
		s.log.Info("a site was removed, its connection is cut", "site", c.AuthorizedUser)
		problems = append(problems, s.nats.DisconnectClientByID(c.Cid))
	}
	return errors.Join(problems...)
}

// serverLog passes on what the server warns of. The rest is about each connection.
type serverLog struct{ log *slog.Logger }

func (l serverLog) Noticef(string, ...any) {}
func (l serverLog) Debugf(string, ...any)  {}
func (l serverLog) Tracef(string, ...any)  {}

func (l serverLog) Warnf(format string, v ...any) {
	message := fmt.Sprintf(format, v...)
	if strings.Contains(message, "TLS Handshake First") {
		return // it warns that others cannot connect, which is what we want
	}
	l.log.Warn("server for the sites", "message", message)
}

func (l serverLog) Errorf(format string, v ...any) {
	l.log.Warn("server for the sites", "error", fmt.Sprintf(format, v...))
}

func (l serverLog) Fatalf(format string, v ...any) {
	l.log.Error("server for the sites", "error", fmt.Sprintf(format, v...))
}
