// Package licensing keeps at hand how this installation stands with its licence.
package licensing

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/lecorrr/cctv-platform/internal/licence"
	"github.com/lecorrr/cctv-platform/internal/postgres"
)

const readInterval = time.Minute

var daysLeft = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Name: "licence_days_left",
	Help: "Days until the state ends that the installation is in: trial, valid or grace. 0 when it has ended.",
}, []string{"state"})

// View is how the installation stands, and what that was judged by.
type View struct {
	licence.Standing
	Installation uuid.UUID
	Usage        licence.Usage
	// Why the licence that is installed does not count. Empty when it does, and without one.
	Problem string
}

func Read(ctx context.Context, store *postgres.Store, vendor licence.Keys) (View, error) {
	record, usage, err := store.LicenceRecord(ctx)
	if err != nil {
		return View{}, err
	}
	v := View{Installation: record.Installation, Usage: usage}
	if v.Standing, err = licence.Assess(record, vendor, time.Now()); err != nil {
		v.Problem = err.Error()
	}
	return v, nil
}

// Keeper reads the licence once a minute. While PostgreSQL is away the last view stays: an outage of a database is not
// the end of a licence.
type Keeper struct {
	store  *postgres.Store
	vendor licence.Keys
	log    *slog.Logger

	mu   sync.Mutex
	last *View
}

func NewKeeper(store *postgres.Store, vendor licence.Keys, log *slog.Logger) *Keeper {
	return &Keeper{store: store, vendor: vendor, log: log}
}

func (k *Keeper) Current(ctx context.Context) (View, error) {
	k.mu.Lock()
	last := k.last
	k.mu.Unlock()
	if last != nil {
		return *last, nil
	}
	return k.read(ctx)
}

func (k *Keeper) Run(ctx context.Context) error {
	for {
		if _, err := k.read(ctx); err != nil && ctx.Err() == nil {
			k.log.Warn("cannot read the licence", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(readInterval):
		}
	}
}

func (k *Keeper) read(ctx context.Context) (View, error) {
	v, err := Read(ctx, k.store, k.vendor)
	if err != nil {
		return View{}, err
	}
	left := 0.0
	if !v.Until.IsZero() {
		left = time.Until(v.Until).Hours() / 24
	}

	k.mu.Lock()
	before := k.last
	k.last = &v
	k.mu.Unlock()
	if before == nil || before.State != v.State {
		daysLeft.Reset()
	}
	daysLeft.WithLabelValues(string(v.State)).Set(left)
	if before == nil || before.State != v.State || before.Problem != v.Problem {
		level := slog.LevelInfo
		if v.State == licence.Grace || v.State == licence.Ended || v.Problem != "" {
			level = slog.LevelWarn
		}
		k.log.Log(ctx, level, "licence", "state", v.State, "until", v.Until, "problem", v.Problem)
	}
	return v, nil
}
