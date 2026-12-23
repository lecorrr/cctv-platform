package service

import (
	"context"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	running = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "service_running", Help: "1 with the version that runs.",
	}, []string{"version"})
	has = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "service_has", Help: "1 while what the service cannot do without is there, by what it is.",
	}, []string{"what"})
	logged = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "log_messages_total", Help: "Messages in the log, by level. It says when something began, also after the log is gone.",
	}, []string{"level"})
)

// counted counts what it passes on.
type counted struct{ slog.Handler }

func (h counted) Handle(ctx context.Context, r slog.Record) error {
	logged.WithLabelValues(r.Level.String()).Inc()
	return h.Handler.Handle(ctx, r)
}

func (h counted) WithAttrs(attrs []slog.Attr) slog.Handler {
	return counted{h.Handler.WithAttrs(attrs)}
}

func (h counted) WithGroup(name string) slog.Handler { return counted{h.Handler.WithGroup(name)} }
