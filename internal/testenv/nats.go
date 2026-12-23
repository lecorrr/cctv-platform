// Package testenv starts what the integration tests need.
package testenv

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/bus"
)

var natsUsers = []string{"setup", "ingest", "indexer", "alerter", "recorder", "api", "centre", "uplink"}

// NATS is a real server in this process, with the users and permissions of the deployed configuration.
type NATS struct {
	t        *testing.T
	storeDir string
	port     int
	server   *server.Server
}

func StartNATS(t *testing.T) *NATS {
	t.Helper()
	n := &NATS{t: t, storeDir: t.TempDir(), port: server.RANDOM_PORT}
	for _, user := range natsUsers {
		t.Setenv("NATS_"+strings.ToUpper(user)+"_PASSWORD", password(user))
	}
	n.Start()
	t.Cleanup(n.Stop)
	return n
}

// Start also restarts the server on the same port and data after Stop.
func (n *NATS) Start() {
	n.t.Helper()
	opts, err := server.ProcessConfigFile(filepath.Join(RepoRoot(), "deploy", "nats", "nats.conf"))
	require.NoError(n.t, err)
	opts.Host, opts.Port, opts.HTTPPort, opts.StoreDir = "127.0.0.1", n.port, 0, n.storeDir
	opts.NoLog, opts.NoSigs = true, true
	n.server, err = server.NewServer(opts)
	require.NoError(n.t, err)
	n.server.Start()
	require.True(n.t, n.server.ReadyForConnections(10*time.Second), "the NATS server did not start")
	if n.port == server.RANDOM_PORT {
		var port int
		_, err := fmt.Sscanf(n.server.Addr().String(), "127.0.0.1:%d", &port)
		require.NoError(n.t, err)
		n.port = port
	}
}

func (n *NATS) Stop() {
	n.server.Shutdown()
	n.server.WaitForShutdown()
}

func (n *NATS) Config(user string) bus.Config {
	return bus.Config{URL: fmt.Sprintf("nats://127.0.0.1:%d", n.port), User: user, Password: password(user)}
}

func (n *NATS) Connect(user string) (*nats.Conn, jetstream.JetStream) {
	n.t.Helper()
	nc, err := bus.Connect(n.Config(user), Logger(n.t))
	require.NoError(n.t, err)
	n.t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	require.NoError(n.t, err)
	return nc, js
}

// Setup creates the streams and consumers as the setup command does.
func (n *NATS) Setup() {
	n.t.Helper()
	_, js := n.Connect("setup")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(n.t, bus.Setup(ctx, js, bus.Sizes{DetectionsMaxAge: time.Hour, DetectionsMaxBytes: 64 << 20}))
}

func password(user string) string { return "test-" + user }

// Logger writes to the test's output, which shows only when the test fails.
func Logger(t *testing.T) *slog.Logger {
	return slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn}))
}

func RepoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..")
}
