//go:build integration

package testenv

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/postgres"
)

// Postgres is an empty, migrated database of its own for one test.
type Postgres struct {
	t   *testing.T
	url *url.URL
}

// StartPostgres needs TEST_POSTGRES_URL, a superuser's URL of a PostgreSQL 18 server for tests.
func StartPostgres(t *testing.T) *Postgres {
	t.Helper()
	base := Require(t, "TEST_POSTGRES_URL")
	server, err := url.Parse(base)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, base)
	require.NoError(t, err)
	defer admin.Close(ctx)

	for _, role := range []string{"cctv_ingest", "cctv_alerter", "cctv_recorder", "cctv_api", "cctv_centre", "cctv_uplink"} {
		_, err := admin.Exec(ctx, fmt.Sprintf(`DO $$ BEGIN
			CREATE ROLE %s LOGIN PASSWORD 'test';
		EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL; END $$`, role))
		require.NoError(t, err)
	}
	name := "cctv_test_" + strings.ToLower(rand.Text()[:12])
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		admin, err := pgx.Connect(ctx, base)
		if err != nil {
			t.Errorf("drop %s: %v", name, err)
			return
		}
		defer admin.Close(ctx)
		if _, err := admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})

	server.Path = "/" + name
	db := &Postgres{t: t, url: server}
	require.NoError(t, postgres.Migrate(ctx, db.OwnerURL()))
	return db
}

func (p *Postgres) OwnerURL() string { return p.url.String() }

func (p *Postgres) RoleURL(role string) string {
	u := *p.url
	u.User = url.UserPassword(role, "test")
	return u.String()
}

// Store connects with the role of one service.
func (p *Postgres) Store(role string) *postgres.Store {
	p.t.Helper()
	store, err := postgres.Open(context.Background(), p.RoleURL(role), "test")
	require.NoError(p.t, err)
	p.t.Cleanup(store.Close)
	return store
}

// Exec runs a statement as the owner, past the services' rights.
func (p *Postgres) Exec(sql string, args ...any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, p.OwnerURL())
	require.NoError(p.t, err)
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, sql, args...)
	return err
}

func (p *Postgres) Value(dest any, sql string, args ...any) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, p.OwnerURL())
	require.NoError(p.t, err)
	defer conn.Close(ctx)
	require.NoError(p.t, conn.QueryRow(ctx, sql, args...).Scan(dest))
}

// Require fails the test when the environment lacks a server, so that a run without one is not taken for a pass.
func Require(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	require.NotEmpty(t, value, "%s is not set; run the integration tests with make test-integration", name)
	return value
}
