// Package alerter raises an alert when a camera sees a watched plate.
package alerter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/watchlist"
)

// A change is announced over NATS. The interval covers an announcement that got lost.
const refreshInterval = 30 * time.Second

var (
	watched = promauto.NewGauge(prometheus.GaugeOpts{Name: "alerter_watched_plates", Help: "Plates in force."})
	delay   = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "alert_delay_seconds", Help: "From the report of a detection to its stored alert.",
		Buckets: []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 60, 600},
	})
)

type Store interface {
	WatchedPlates(ctx context.Context) ([]watchlist.Entry, error)
	RecordSighting(ctx context.Context, s alert.Sighting) (bool, error)
}

type Alerter struct {
	store Store
	// Called after new alerts were committed.
	announce func()
	log      *slog.Logger
	list     atomic.Pointer[watchlist.List]
	reload   chan struct{}
}

func New(store Store, announce func(), log *slog.Logger) *Alerter {
	return &Alerter{store: store, announce: announce, log: log, reload: make(chan struct{}, 1)}
}

// Reload reads the watchlist again soon.
func (a *Alerter) Reload() {
	select {
	case a.reload <- struct{}{}:
	default:
	}
}

// KeepWatchlist returns when the context ends. While PostgreSQL is away the last known list stays in use.
func (a *Alerter) KeepWatchlist(ctx context.Context) error {
	for {
		wait := refreshInterval
		if err := a.load(ctx); err != nil {
			if ctx.Err() == nil {
				a.log.Warn("cannot read the watchlist", "error", err)
			}
			if a.list.Load() == nil {
				wait = time.Second
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-a.reload:
		case <-time.After(wait):
		}
	}
}

func (a *Alerter) load(ctx context.Context) error {
	entries, err := a.store.WatchedPlates(ctx)
	if err != nil {
		return err
	}
	a.list.Store(watchlist.NewList(entries))
	watched.Set(float64(len(entries)))
	return nil
}

func (a *Alerter) Ready(context.Context) error {
	if a.list.Load() == nil {
		return errors.New("the watchlist is not loaded yet")
	}
	return nil
}

// Handle records the sightings among the detections. It is called again with the same ones after an error.
func (a *Alerter) Handle(ctx context.Context, detections []detection.Detection) error {
	// Without a list no plate would match, and the detections would be lost for alerts.
	if err := a.Ready(ctx); err != nil {
		return err
	}
	list := a.list.Load()
	raised := false
	defer func() {
		if raised {
			a.announce()
		}
	}()
	for _, d := range detections {
		if d.Plate == nil {
			continue
		}
		for _, match := range list.Find(d.Plate.Text, d.Plate.Confidence, d.SeenAt) {
			changed, err := a.store.RecordSighting(ctx, alert.Sighting{
				DetectionID: d.ID, WatchEntryID: match.Entry.ID, CameraID: d.CameraID,
				PlateRead: d.Plate.Text, Lookalike: match.Lookalike, SeenAt: d.SeenAt,
			})
			if errors.Is(err, postgres.ErrRefused) {
				return bus.Permanent(err)
			}
			if err != nil {
				return fmt.Errorf("record a sighting: %w", err)
			}
			if changed {
				raised = true
				delay.Observe(time.Since(d.ReceivedAt).Seconds())
			}
		}
	}
	return nil
}
