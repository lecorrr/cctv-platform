//go:build integration

package testenv

import (
	"context"
	"crypto/rand"
	"strconv"
	"strings"
	"testing"
	"time"

	driver "github.com/qdrant/go-client/qdrant"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/qdrant"
)

// StartQdrant returns the access to an empty collection of its own for one test.
// It needs TEST_QDRANT_HOST, TEST_QDRANT_PORT and TEST_QDRANT_API_KEY of a server for tests.
func StartQdrant(t *testing.T) qdrant.Config {
	t.Helper()
	port, err := strconv.Atoi(Require(t, "TEST_QDRANT_PORT"))
	require.NoError(t, err)
	cfg := qdrant.Config{
		Host: Require(t, "TEST_QDRANT_HOST"), Port: port, APIKey: Require(t, "TEST_QDRANT_API_KEY"),
		Collection: "test_" + strings.ToLower(rand.Text()[:12]),
	}
	index, err := qdrant.Open(cfg)
	require.NoError(t, err)
	defer index.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	require.NoError(t, index.Setup(ctx))
	t.Cleanup(func() {
		client, err := driver.NewClient(&driver.Config{Host: cfg.Host, Port: cfg.Port, APIKey: cfg.APIKey, SkipCompatibilityCheck: true})
		if err != nil {
			t.Errorf("drop %s: %v", cfg.Collection, err)
			return
		}
		defer client.Close()
		if err := client.DeleteCollection(context.Background(), cfg.Collection); err != nil {
			t.Errorf("drop %s: %v", cfg.Collection, err)
		}
	})
	return cfg
}
