package postgres_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/postgres"
)

// A server whose disk hangs takes the connection and says nothing. A network that swallows the packets looks the same from
// here, and Kubernetes can do that while no pod stands behind the name of a service.
func TestAServerThatSaysNothingIsGivenUp(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = silent.Close() })
	url := "postgres://somebody@" + silent.Addr().String() + "/cctv"

	for name, ask := range map[string]func(context.Context) error{
		"a service": func(ctx context.Context) error {
			store, err := postgres.Open(ctx, url, "test")
			require.NoError(t, err)
			defer store.Close()
			return store.Ready(ctx)
		},
		"the setup that waits for it": func(ctx context.Context) error { return postgres.Ping(ctx, url) },
		"the roles":                   func(ctx context.Context) error { return postgres.SetUpRoles(ctx, url, nil) },
		"the migrations":              func(ctx context.Context) error { return postgres.Migrate(ctx, url) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			require.Error(t, ask(ctx))
			assert.NoError(t, ctx.Err(), "the caller gave up first")
		})
	}
}
