package postgres

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
)

// Ping makes a connection of its own, so it also works before the services' roles are there.
func Ping(ctx context.Context, url string) error {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	return conn.Ping(ctx)
}

// SetUpRoles creates the services' roles or gives them their passwords, so that an update can bring a new service. It
// needs the owner's rights and goes before Migrate, which grants the roles what they need.
func SetUpRoles(ctx context.Context, url string, passwords map[string]string) error {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return fmt.Errorf("PostgreSQL roles: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	for _, role := range slices.Sorted(maps.Keys(passwords)) {
		// This statement takes no parameters, so the server itself quotes the name and the password.
		var statement string
		err := conn.QueryRow(ctx, `
			SELECT format('%s ROLE %I LOGIN PASSWORD %L',
				CASE WHEN EXISTS (SELECT FROM pg_roles WHERE rolname = $1) THEN 'ALTER' ELSE 'CREATE' END, $1::text, $2::text)`,
			role, passwords[role]).Scan(&statement)
		if err != nil {
			return fmt.Errorf("PostgreSQL role %s: %w", role, err)
		}
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("PostgreSQL role %s: %w", role, err)
		}
	}
	return nil
}
