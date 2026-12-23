// Package operator serves the API for operators, analysts and auditors.
package operator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	middleware "github.com/oapi-codegen/nethttp-middleware"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/lecorrr/cctv-platform/internal/access"
	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/gen/operatorapi"
	"github.com/lecorrr/cctv-platform/internal/licence"
	"github.com/lecorrr/cctv-platform/internal/licensing"
	"github.com/lecorrr/cctv-platform/internal/mediamtx"
	"github.com/lecorrr/cctv-platform/internal/plate"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
	"github.com/lecorrr/cctv-platform/internal/search"
	"github.com/lecorrr/cctv-platform/internal/service"
	"github.com/lecorrr/cctv-platform/internal/videofiles"
)

const maxBody = 1 << 20

var (
	errForbidden      = errors.New("your role does not allow this")
	errBadCredentials = errors.New("the login or the password is wrong")
	errNoSession      = errors.New("sign in first")

	requestSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name: "api_request_seconds", Help: "Time to answer, by operation and status.", Buckets: prometheus.ExponentialBuckets(0.002, 2.5, 10),
	}, []string{"operation", "status"})
)

type Dependencies struct {
	Store   *postgres.Store
	Events  *clickhouse.Store
	Vectors *qdrant.Index
	// The videos of alerts, and the recordings that they are cut from.
	Videos     *videofiles.Dir
	Recordings *mediamtx.Recordings
	Licence    *licensing.Keeper
	NATS       *nats.Conn
	Stream     jetstream.JetStream
	// Called after a change was committed with a message in the outbox.
	Announce func()
	// Addresses whose X-Forwarded-For header is believed.
	TrustedProxies []netip.Prefix
	Log            *slog.Logger
}

type server struct {
	Dependencies
	// Hashing a password takes 64 MB, so only a few run at a time.
	hashing chan struct{}
}

// Everybody who is signed in may use these.
var openOperations = map[string]bool{"DeleteCurrentSession": true, "GetCurrentUser": true, "GetLicence": true}

// What the licence has to cover, beside the permission of the user.
var licensed = map[string]func(licence.Standing) error{
	"SearchDetections":      licence.Standing.AllowsSearch,
	"SearchSimilarVehicles": func(s licence.Standing) error { return s.Allows(licence.AppearanceSearch) },
	"SearchSites":           func(s licence.Standing) error { return s.Allows(licence.Exchange) },
}

var permissions = map[string]access.Permission{
	"ListCameras":           access.ReadCameras,
	"ListRecordings":        access.PlayRecordings,
	"PlayRecording":         access.PlayRecordings,
	"ListWatchEntries":      access.ReadWatchlist,
	"CreateWatchEntry":      access.EditWatchlist,
	"RemoveWatchEntry":      access.EditWatchlist,
	"ListAlerts":            access.ReadAlerts,
	"GetAlert":              access.ReadAlerts,
	"GetAlertVideo":         access.ReadAlerts,
	"StreamAlerts":          access.ReadAlerts,
	"AcknowledgeAlert":      access.HandleAlerts,
	"CloseAlert":            access.HandleAlerts,
	"SearchDetections":      access.RunSearches,
	"SearchSimilarVehicles": access.RunSearches,
	"SearchSites":           access.RunSearches,
	"ListSites":             access.ReadCameras,
	"ListSiteAlerts":        access.ReadAlerts,
	"ListAuditRecords":      access.ReadAudit,
	"VerifyAuditLog":        access.ReadAudit,
}

type caller struct {
	user     postgres.User
	token    string
	remoteIP string
}

type callerKey struct{}

func callerFrom(ctx context.Context) caller { return ctx.Value(callerKey{}).(caller) }

// Handler serves the operator API. A request passes the sign-in, the contract, the permission and then the operation.
func Handler(deps Dependencies) (http.Handler, error) {
	s := &server{Dependencies: deps, hashing: make(chan struct{}, 4)}
	spec, err := operatorapi.GetSpec()
	if err != nil {
		return nil, fmt.Errorf("API contract: %w", err)
	}
	strict := operatorapi.NewStrictHandlerWithOptions(s, []operatorapi.StrictMiddlewareFunc{s.authorize}, operatorapi.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			service.NewProblem(http.StatusBadRequest, err.Error()).Write(w)
		},
		ResponseErrorHandlerFunc: s.writeError,
	})
	operations := operatorapi.HandlerWithOptions(strict, operatorapi.StdHTTPServerOptions{})

	checkContract := middleware.OapiRequestValidatorWithOptions(spec, &middleware.Options{
		DoNotValidateServers: true,
		Options:              openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc},
		ErrorHandlerWithOpts: func(_ context.Context, err error, w http.ResponseWriter, _ *http.Request, opts middleware.ErrorHandlerOpts) {
			// The rest of the message repeats the whole schema.
			detail, _, _ := strings.Cut(err.Error(), "\n")
			service.NewProblem(opts.StatusCode, detail).Write(w)
		},
	})
	mux := http.NewServeMux()
	// The generated code leaves the event stream out, also from its copy of the contract.
	mux.Handle("GET /v1/alerts/stream", s.streamHandler())
	mux.Handle("/", checkContract(operations))
	return s.measure(s.authenticate(mux)), nil
}

func (s *server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		c := caller{remoteIP: clientIP(r, s.TrustedProxies)}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/sessions" {
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok {
				s.writeError(w, r, errNoSession)
				return
			}
			var err error
			c.token = token
			if c.user, err = s.Store.SessionUser(r.Context(), token); errors.Is(err, postgres.ErrNotFound) {
				s.writeError(w, r, errNoSession)
				return
			} else if err != nil {
				s.writeError(w, r, err)
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, c)))
	})
}

// clientIP returns the address that connected, or behind trusted proxies the one that the first of them saw. Whatever
// the client wrote into the header itself stands further left and is not believed.
func clientIP(r *http.Request, trusted []netip.Prefix) string {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	ip := peer.Addr().Unmap()
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for _, hop := range slices.Backward(hops) {
		if !slices.ContainsFunc(trusted, func(p netip.Prefix) bool { return p.Contains(ip) }) {
			break
		}
		before, err := netip.ParseAddr(strings.TrimSpace(hop))
		if err != nil {
			break
		}
		ip = before.Unmap()
	}
	return ip.String()
}

func (s *server) authorize(next operatorapi.StrictHandlerFunc, operation string) operatorapi.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		setOperation(w, operation)
		if operation != "CreateSession" {
			if err := s.allow(ctx, operation); err != nil {
				return nil, err
			}
		}
		if covered, ok := licensed[operation]; ok {
			view, err := s.Licence.Current(ctx)
			if err != nil {
				return nil, err
			}
			if err := covered(view.Standing); err != nil {
				return nil, err
			}
		}
		return next(ctx, w, r, request)
	}
}

// allowed is false for an operation without a rule, so that a new one is closed until somebody opens it.
func allowed(role access.Role, operation string) bool {
	permission, ruled := permissions[operation]
	return openOperations[operation] || ruled && role.Can(permission)
}

func (s *server) allow(ctx context.Context, operation string) error {
	c := callerFrom(ctx)
	if allowed(c.user.Role, operation) {
		return nil
	}
	if err := s.Store.RecordAudit(ctx, audit.Entry{Actor: c.user.Login, Action: audit.AccessDenied, Object: operation, RemoteIP: c.remoteIP}); err != nil {
		return err
	}
	return errForbidden
}

func (s *server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	if rec, ok := w.(*recorder); ok && rec.started {
		// A video broke off. Cutting the connection tells the client, which text at the end of the video would not.
		if r.Context().Err() == nil {
			s.Log.Error("an answer broke off", "method", r.Method, "path", r.URL.Path, "error", err)
		}
		panic(http.ErrAbortHandler)
	}
	status, detail := http.StatusInternalServerError, ""
	switch {
	case errors.Is(err, errNoSession), errors.Is(err, errBadCredentials):
		status, detail = http.StatusUnauthorized, err.Error()
	case errors.Is(err, errForbidden), errors.Is(err, licence.ErrNotCovered):
		status, detail = http.StatusForbidden, err.Error()
	case errors.Is(err, postgres.ErrNotFound), errors.Is(err, qdrant.ErrNotFound), errors.Is(err, errNoVideo):
		status, detail = http.StatusNotFound, err.Error()
	case errors.Is(err, postgres.ErrConflict):
		status, detail = http.StatusConflict, err.Error()
	case errors.Is(err, search.ErrInvalid), errors.Is(err, plate.ErrInvalid):
		status, detail = http.StatusBadRequest, err.Error()
	case r.Context().Err() != nil:
		return // the client has left
	case errors.Is(err, mediamtx.ErrUnavailable):
		status, detail = http.StatusServiceUnavailable, "the recordings are not available, try again later"
	case isOutage(err):
		status, detail = http.StatusServiceUnavailable, "a database is not available, try again later"
	}
	if status >= http.StatusInternalServerError {
		s.Log.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	}
	service.NewProblem(status, detail).Write(w)
}

// isOutage tells a database that is away from a mistake in this program.
func isOutage(err error) bool {
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		return false // a file, not a database, though every error of the system passes for a net.Error too
	}
	if _, ok := errors.AsType[net.Error](err); ok {
		return true // cannot be reached, its name does not resolve, or it did not answer in time
	}
	if pg, ok := errors.AsType[*pgconn.PgError](err); ok {
		return strings.HasPrefix(pg.Code, "57P") || strings.HasPrefix(pg.Code, "53") // starts, stops or has no room
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || // stopped in the middle of an answer
		errors.Is(err, nats.ErrTimeout) || errors.Is(err, nats.ErrNoResponders) || grpcstatus.Code(err) == codes.Unavailable
}

// recorder remembers what the metrics need. Its Unwrap lets the event stream flush through it.
type recorder struct {
	http.ResponseWriter
	status    int
	started   bool
	operation string
}

func (r *recorder) WriteHeader(status int) {
	r.status, r.started = status, true
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func setOperation(w http.ResponseWriter, operation string) {
	if r, ok := w.(*recorder); ok {
		r.operation = operation
	}
}

func (s *server) measure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w, status: http.StatusOK, operation: "none"}
		next.ServeHTTP(rec, r)
		if rec.operation != "StreamAlerts" {
			requestSeconds.WithLabelValues(rec.operation, fmt.Sprint(rec.status)).Observe(time.Since(start).Seconds())
		}
	})
}
