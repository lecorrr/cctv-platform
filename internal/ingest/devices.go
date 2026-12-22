package ingest

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/lecorrr/cctv-platform/internal/postgres"
)

const (
	refreshDevices = 30 * time.Second
	// However many wrong keys come in, the database is asked once a second.
	minRefreshInterval = time.Second
)

type device struct {
	id      uuid.UUID
	cameras map[uuid.UUID]struct{}
}

// Devices is a copy of the registered devices. Reports are accepted from it while PostgreSQL is away.
type Devices struct {
	load  func(context.Context) ([]postgres.Device, error)
	log   *slog.Logger
	byKey atomic.Pointer[map[[32]byte]device]

	mu        sync.Mutex // held during a refresh
	refreshed time.Time  // when the last refresh began, successful or not
}

func NewDevices(load func(context.Context) ([]postgres.Device, error), log *slog.Logger) *Devices {
	return &Devices{load: load, log: log}
}

func (d *Devices) Run(ctx context.Context) error {
	for {
		d.refresh(ctx, time.Now())
		wait := refreshDevices
		if d.byKey.Load() == nil {
			wait = time.Second
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// refresh reads the devices again, unless another call has done so since the given time.
func (d *Devices) refresh(ctx context.Context, since time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refreshed.After(since) {
		return
	}
	time.Sleep(time.Until(d.refreshed.Add(minRefreshInterval)))
	d.refreshed = time.Now()
	loading, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	devices, err := d.load(loading)
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("cannot read the devices, keeping the last known ones", "error", err)
		}
		return
	}
	byKey := make(map[[32]byte]device, len(devices))
	for _, known := range devices {
		cameras := make(map[uuid.UUID]struct{}, len(known.Cameras))
		for _, id := range known.Cameras {
			cameras[id] = struct{}{}
		}
		byKey[known.KeyHash] = device{id: known.ID, cameras: cameras}
	}
	d.byKey.Store(&byKey)
}

// Ready fails until the devices were read once.
func (d *Devices) Ready(context.Context) error {
	if d.byKey.Load() == nil {
		return errors.New("the devices are not loaded yet")
	}
	return nil
}

// find needs devices that are Ready.
func (d *Devices) find(ctx context.Context, key string) (device, bool) {
	asked, hash := time.Now(), sha256.Sum256([]byte(key))
	if found, ok := (*d.byKey.Load())[hash]; ok {
		return found, true
	}
	// The device may have been registered a moment ago. Others wait for this refresh, so it outlives the request.
	d.refresh(context.WithoutCancel(ctx), asked)
	found, ok := (*d.byKey.Load())[hash]
	return found, ok
}
