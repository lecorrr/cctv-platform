// Package service runs a process: configuration, logs, metrics, health checks and a clean stop.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/sync/errgroup"
)

// Version is set by the build.
var Version = "dev"

const (
	stopTimeout  = 20 * time.Second
	checkTimeout = 3 * time.Second
)

type settings struct {
	LogLevel    slog.Level `env:"LOG_LEVEL" envDefault:"INFO"`
	MonitorAddr string     `env:"MONITOR_ADDR" envDefault:":9090"`
}

// Service is what a process gets from Main.
type Service struct {
	Log *slog.Logger

	group *errgroup.Group
	ctx   context.Context

	started atomic.Bool

	mu     sync.Mutex
	checks map[string]func(context.Context) error
}

// Main reads the configuration from the environment and starts the process. setup wires it and returns; the
// parts it passed to Go keep running until a signal arrives or one of them fails.
func Main[C any](name string, setup func(*Service, C) error) {
	if err := run(name, setup); err != nil {
		newLog(name, slog.LevelInfo).Error("stopped", "error", err)
		os.Exit(1)
	}
}

func newLog(name string, level slog.Level) *slog.Logger {
	handler := counted{slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})}
	return slog.New(handler).With("service", name, "version", Version)
}

func run[C any](name string, setup func(*Service, C) error) error {
	base, err := env.ParseAs[settings]()
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	cfg, err := env.ParseAs[C]()
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	log := newLog(name, base.LogLevel)
	slog.SetDefault(log) // some libraries use it

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	group, ctx := errgroup.WithContext(ctx)
	s := &Service{Log: log, group: group, ctx: ctx, checks: map[string]func(context.Context) error{}}
	if err := s.ServeHTTP("monitor", base.MonitorAddr, s.monitor()); err != nil {
		return err
	}
	if err := setup(s, cfg); err != nil {
		return err
	}
	s.started.Store(true)
	log.Info("started")
	running.WithLabelValues(Version).Set(1)
	go s.watchChecks(ctx)
	<-ctx.Done()
	// A second signal ends the process at once.
	stop()

	done := make(chan error, 1)
	go func() { done <- group.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			log.Info("stopped")
		}
		return err
	case <-time.After(stopTimeout):
		return errors.New("some parts did not stop in time")
	}
}

// Context ends when the process has to stop.
func (s *Service) Context() context.Context { return s.ctx }

// Go runs a part of the service. When it returns an error, the whole process stops with it.
func (s *Service) Go(part string, run func(context.Context) error) {
	s.group.Go(func() error {
		if err := run(s.ctx); err != nil {
			return fmt.Errorf("%s: %w", part, err)
		}
		return nil
	})
}

// Needs adds a check to /readyz.
func (s *Service) Needs(name string, check func(context.Context) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checks[name] = check
}

// ServeHTTP returns when the port is open.
func (s *Service) ServeHTTP(part, addr string, handler http.Handler) error {
	listener, err := new(net.ListenConfig).Listen(s.ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("%s: %w", part, err)
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
		ErrorLog:          slog.NewLogLogger(s.Log.Handler(), slog.LevelWarn),
		// Requests end with the process, also the event streams that would stay open for hours.
		BaseContext: func(net.Listener) context.Context { return s.ctx },
	}
	s.Go(part, func(ctx context.Context) error {
		stopped := make(chan error, 1)
		go func() {
			<-ctx.Done()
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout/2)
			defer cancel()
			stopped <- server.Shutdown(ctx)
		}()
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return <-stopped
	})
	return nil
}

func (s *Service) monitor() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), checkTimeout)
		defer cancel()
		result, ready := s.ready(ctx)
		w.Header().Set("Content-Type", "application/json")
		if !ready {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(result)
	})
	return mux
}

func (s *Service) ready(ctx context.Context) (map[string]string, bool) {
	// Before that, not every check is there and not every port is open.
	if !s.started.Load() {
		return map[string]string{"version": Version, "setup": "not finished"}, false
	}
	s.mu.Lock()
	checks := maps.Clone(s.checks)
	s.mu.Unlock()
	result, ready := map[string]string{"version": Version}, true
	for name, check := range checks {
		result[name] = "ok"
		if err := check(ctx); err != nil {
			result[name], ready = err.Error(), false
		}
	}
	return result, ready
}

const checkInterval = 10 * time.Second

// watchChecks keeps the results of the checks as a metric, so that somebody can see later what was missing and when.
func (s *Service) watchChecks(ctx context.Context) {
	for {
		attempt, cancel := context.WithTimeout(ctx, checkTimeout)
		result, _ := s.ready(attempt)
		cancel()
		delete(result, "version")
		for name, text := range result {
			value := 0.0
			if text == "ok" {
				value = 1
			}
			has.WithLabelValues(name).Set(value)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(checkInterval):
		}
	}
}
