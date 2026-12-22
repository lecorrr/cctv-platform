// Package relay publishes the changes that services left in the outbox.
package relay

import (
	"context"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/postgres"
)

const (
	interval = time.Second
	timeout  = 10 * time.Second
)

// Relay runs in every service that writes to the outbox. One of them publishes at a time.
type Relay struct {
	store *postgres.Store
	js    jetstream.JetStream
	log   *slog.Logger
	wake  chan struct{}
}

func New(store *postgres.Store, js jetstream.JetStream, log *slog.Logger) *Relay {
	return &Relay{store: store, js: js, log: log, wake: make(chan struct{}, 1)}
}

// Wake publishes at once instead of at the next interval. Call it after a commit.
func (r *Relay) Wake() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Relay) Run(ctx context.Context) error {
	for {
		if err := r.drain(ctx); err != nil && ctx.Err() == nil {
			r.log.Warn("the outbox waits", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-r.wake:
		case <-time.After(interval):
		}
	}
}

func (r *Relay) drain(ctx context.Context) error {
	for {
		count, err := r.publishBatch(ctx)
		if err != nil || count == 0 {
			return err
		}
	}
}

func (r *Relay) publishBatch(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return r.store.PublishOutbox(ctx, func(stored []postgres.OutboxMessage) error {
		messages := make([]bus.Message, len(stored))
		for i, m := range stored {
			messages[i] = bus.Message{Subject: m.Subject, ID: m.MessageID, Data: m.Payload}
		}
		return bus.Publish(ctx, r.js, messages)
	})
}
