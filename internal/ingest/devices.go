package ingest

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/lecorrr/cctv-platform/internal/postgres"
)

const refreshDevices = 30 * time.Second

type device struct {
	id      uuid.UUID
	cameras map[uuid.UUID]struct{}
}

// Devices is a copy of the registered devices. Reports are accepted from it while PostgreSQL is away.
type Devices struct {
	load  func(context.Context) ([]postgres.Device, error)
	log   *slog.Logger
	byKey atomic.Pointer[map[[32]byte]device]
}

func NewDevices(load func(context.Context) ([]postgres.Device, error), log *slog.Logger) *Devices {
	return &Devices{load: load, log: log}
}

func (d *Devices) Run(ctx context.Context) error {
	for {
		if err := d.refresh(ctx); err != nil && ctx.Err() == nil {
			d.log.Warn("cannot read the devices, keeping the last known ones", "error", err)
		}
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

func (d *Devices) refresh(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	devices, err := d.load(ctx)
	if err != nil {
		return err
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
	return nil
}

// Ready fails until the devices were read once.
func (d *Devices) Ready(context.Context) error {
	if d.byKey.Load() == nil {
		return errors.New("the devices are not loaded yet")
	}
	return nil
}

func (d *Devices) find(key string) (device, bool) {
	byKey := d.byKey.Load()
	if byKey == nil {
		return device{}, false
	}
	found, ok := (*byKey)[sha256.Sum256([]byte(key))]
	return found, ok
}
