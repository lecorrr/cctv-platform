package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/lecorrr/cctv-platform/internal/access"
	"github.com/lecorrr/cctv-platform/internal/audit"
)

const (
	maxFailedSignIns = 5
	lockFor          = 15 * time.Minute
)

type User struct {
	ID    uuid.UUID
	Login string
	Role  access.Role
}

// SignInRecord is what a password check needs.
type SignInRecord struct {
	User
	PasswordHash string
	// Locked after repeated failures, or disabled.
	Refused bool
}

func (s *Store) SignInRecord(ctx context.Context, login string) (SignInRecord, error) {
	var r SignInRecord
	err := s.pool.QueryRow(ctx, `
		SELECT id, login, role, password_hash, disabled_at IS NOT NULL OR coalesce(locked_until > now(), false)
		FROM users WHERE login = $1`, login).Scan(&r.ID, &r.Login, &r.Role, &r.PasswordHash, &r.Refused)
	if errors.Is(err, pgx.ErrNoRows) {
		return SignInRecord{}, ErrNotFound
	}
	if err != nil {
		return SignInRecord{}, fmt.Errorf("read user: %w", err)
	}
	return r, nil
}

// RecordFailedSignIn locks the account at the fifth failure in a row.
func (s *Store) RecordFailedSignIn(ctx context.Context, userID uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE users SET
			failed_sign_ins = CASE WHEN failed_sign_ins + 1 >= $2 THEN 0 ELSE failed_sign_ins + 1 END,
			locked_until    = CASE WHEN failed_sign_ins + 1 >= $2 THEN now() + $3::interval ELSE locked_until END
		WHERE id = $1`, userID, maxFailedSignIns, lockFor)
	if err != nil {
		return fmt.Errorf("record failed sign-in: %w", err)
	}
	return nil
}

func (s *Store) CreateSession(ctx context.Context, user User, token string, expiresAt time.Time, remoteIP string) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE expires_at < now()`); err != nil {
			return fmt.Errorf("remove expired sessions: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET failed_sign_ins = 0, locked_until = NULL WHERE id = $1`, user.ID); err != nil {
			return fmt.Errorf("reset failed sign-ins: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
			hashToken(token), user.ID, expiresAt); err != nil {
			return fmt.Errorf("create session: %w", err)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: user.Login, Action: audit.SignIn, RemoteIP: remoteIP})
	})
}

// SessionUser returns ErrNotFound for a token that is unknown, expired or belongs to a disabled user.
func (s *Store) SessionUser(ctx context.Context, token string) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.login, u.role
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.expires_at > now() AND u.disabled_at IS NULL`, hashToken(token)).
		Scan(&u.ID, &u.Login, &u.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("read session: %w", err)
	}
	return u, nil
}

func (s *Store) DeleteSession(ctx context.Context, token string, user User, remoteIP string) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, hashToken(token)); err != nil {
			return fmt.Errorf("delete session: %w", err)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: user.Login, Action: audit.SignOut, RemoteIP: remoteIP})
	})
}

type NewUser struct {
	Login        string
	PasswordHash string
	Role         access.Role
	CameraGroups []string
}

func (s *Store) AddUser(ctx context.Context, actor string, u NewUser) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `INSERT INTO users (login, password_hash, role) VALUES ($1, $2, $3) RETURNING id`,
			u.Login, u.PasswordHash, u.Role).Scan(&id)
		if violates(err, "users_unique_login") {
			return fmt.Errorf("%w: the login %s is taken", ErrConflict, u.Login)
		}
		if err != nil {
			return fmt.Errorf("add user: %w", err)
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO user_camera_groups (user_id, group_id) SELECT $1, id FROM camera_groups WHERE name = ANY($2)`,
			id, u.CameraGroups)
		if err != nil {
			return fmt.Errorf("assign camera groups: %w", err)
		}
		if int(tag.RowsAffected()) != len(u.CameraGroups) {
			return fmt.Errorf("%w: some of the camera groups %q", ErrNotFound, u.CameraGroups)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: actor, Action: audit.UserAdded, Object: u.Login,
			Details: audit.Details("role", u.Role, "camera_groups", u.CameraGroups)})
	})
}

// DisableUser also ends the user's sessions.
func (s *Store) DisableUser(ctx context.Context, actor, login string) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `UPDATE users SET disabled_at = now() WHERE login = $1 AND disabled_at IS NULL RETURNING id`, login).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: no active user %s", ErrNotFound, login)
		}
		if err != nil {
			return fmt.Errorf("disable user: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, id); err != nil {
			return fmt.Errorf("end sessions: %w", err)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: actor, Action: audit.UserDisabled, Object: login})
	})
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
