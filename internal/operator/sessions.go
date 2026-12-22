package operator

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alexedwards/argon2id"

	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/gen/operatorapi"
	"github.com/lecorrr/cctv-platform/internal/postgres"
)

// A session lasts one shift.
const sessionLength = 12 * time.Hour

var hashParams = &argon2id.Params{Memory: 64 * 1024, Iterations: 3, Parallelism: 1, SaltLength: 16, KeyLength: 32}

const minPasswordLength = 15

// HashPassword refuses a password that is too easy to guess and returns the Argon2id hash of any other.
func HashPassword(login, password string) (string, error) {
	if len([]rune(password)) < minPasswordLength {
		return "", fmt.Errorf("the password needs at least %d characters", minPasswordLength)
	}
	if strings.Contains(strings.ToLower(password), strings.ToLower(login)) {
		return "", errors.New("the password contains the login")
	}
	return argon2id.CreateHash(password, hashParams)
}

// The hash of a password that nobody has. Checking against it makes an unknown login take as long as a known one.
var nobody = func() string {
	hash, err := argon2id.CreateHash(rand.Text(), hashParams)
	if err != nil {
		panic(err)
	}
	return hash
}()

func (s *server) CreateSession(ctx context.Context, req operatorapi.CreateSessionRequestObject) (operatorapi.CreateSessionResponseObject, error) {
	c := callerFrom(ctx)
	login := strings.ToLower(strings.TrimSpace(req.Body.Login))
	record, err := s.Store.SignInRecord(ctx, login)
	known := err == nil
	if err != nil && !errors.Is(err, postgres.ErrNotFound) {
		return nil, err
	}
	hash := nobody
	if known {
		hash = record.PasswordHash
	}
	matches, err := s.checkPassword(ctx, req.Body.Password, hash)
	if err != nil {
		return nil, err
	}
	if !known || !matches || record.Refused {
		if known && !matches && !record.Refused {
			if err := s.Store.RecordFailedSignIn(ctx, record.ID); err != nil {
				return nil, err
			}
		}
		actor := login
		if !known {
			// People type their password into the wrong field, so a login that nobody has is not written down.
			actor = "(unknown)"
		}
		if err := s.Store.RecordAudit(ctx, audit.Entry{Actor: actor, Action: audit.SignInRefused, RemoteIP: c.remoteIP}); err != nil {
			return nil, err
		}
		// The same answer for a wrong login, a wrong password and a locked account.
		return nil, errBadCredentials
	}
	token, expiresAt := rand.Text()+rand.Text(), time.Now().Add(sessionLength)
	if err := s.Store.CreateSession(ctx, record.User, token, expiresAt, c.remoteIP); err != nil {
		return nil, err
	}
	user, err := s.describe(ctx, record.User)
	if err != nil {
		return nil, err
	}
	return operatorapi.CreateSession201JSONResponse{Token: token, ExpiresAt: expiresAt.UTC(), User: user}, nil
}

func (s *server) checkPassword(ctx context.Context, password, hash string) (bool, error) {
	select {
	case s.hashing <- struct{}{}:
		defer func() { <-s.hashing }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	matches, err := argon2id.ComparePasswordAndHash(password, hash)
	if err != nil {
		return false, fmt.Errorf("check password: %w", err)
	}
	return matches, nil
}

func (s *server) GetCurrentUser(ctx context.Context, _ operatorapi.GetCurrentUserRequestObject) (operatorapi.GetCurrentUserResponseObject, error) {
	user, err := s.describe(ctx, callerFrom(ctx).user)
	return operatorapi.GetCurrentUser200JSONResponse(user), err
}

func (s *server) DeleteCurrentSession(ctx context.Context, _ operatorapi.DeleteCurrentSessionRequestObject) (operatorapi.DeleteCurrentSessionResponseObject, error) {
	c := callerFrom(ctx)
	return operatorapi.DeleteCurrentSession204Response{}, s.Store.DeleteSession(ctx, c.token, c.user, c.remoteIP)
}

func (s *server) describe(ctx context.Context, user postgres.User) (operatorapi.User, error) {
	groups, err := s.Store.CameraGroups(ctx, user.ID)
	if err != nil {
		return operatorapi.User{}, err
	}
	allowed := user.Role.Permissions()
	names := make([]string, len(allowed))
	for i, p := range allowed {
		names[i] = string(p)
	}
	return operatorapi.User{Login: user.Login, Role: operatorapi.UserRole(user.Role), Permissions: names, CameraGroups: append([]string{}, groups...)}, nil
}
