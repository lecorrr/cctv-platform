//go:build integration

package testenv

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"time"

	driver "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/clickhouse"
)

// StartClickHouse returns the access to an empty, migrated database of its own for one test.
// It needs TEST_CLICKHOUSE_ADDR and TEST_CLICKHOUSE_USER of a server for tests.
func StartClickHouse(t *testing.T) clickhouse.Config {
	t.Helper()
	cfg := clickhouse.Config{
		Addr:     Require(t, "TEST_CLICKHOUSE_ADDR"),
		Database: "cctv_test_" + strings.ToLower(rand.Text()[:12]),
		User:     Require(t, "TEST_CLICKHOUSE_USER"),
		Password: os.Getenv("TEST_CLICKHOUSE_PASSWORD"),
	}
	admin, err := driver.Open(&driver.Options{
		Addr: []string{cfg.Addr}, Auth: driver.Auth{Database: "default", Username: cfg.User, Password: cfg.Password},
	})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	require.NoError(t, admin.Exec(ctx, "CREATE DATABASE "+cfg.Database))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := admin.Exec(ctx, "DROP DATABASE "+cfg.Database); err != nil {
			t.Errorf("drop %s: %v", cfg.Database, err)
		}
		_ = admin.Close()
	})
	require.NoError(t, clickhouse.Migrate(ctx, cfg))
	return cfg
}
