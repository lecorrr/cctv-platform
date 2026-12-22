package bus

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// State is what the stream of detections holds and how much of it waits for each consumer.
type State struct {
	Detections  uint64
	Since       time.Time
	Waiting     map[string]uint64
	DeadLetters uint64
}

func ReadState(ctx context.Context, js jetstream.JetStream) (State, error) {
	stream, err := js.Stream(ctx, Detections)
	if err != nil {
		return State{}, fmt.Errorf("read the stream's state: %w", err)
	}
	info := stream.CachedInfo().State
	state := State{Detections: info.Msgs, Since: info.FirstTime, Waiting: map[string]uint64{}}
	for _, cfg := range consumers()[Detections] {
		consumer, err := stream.Consumer(ctx, cfg.Durable)
		if err != nil {
			return State{}, fmt.Errorf("read the state of %s: %w", cfg.Durable, err)
		}
		info := consumer.CachedInfo()
		state.Waiting[cfg.Durable] = info.NumPending + uint64(info.NumAckPending)
	}
	letters, err := js.Stream(ctx, DeadLetters)
	if err != nil {
		return State{}, fmt.Errorf("read the dead letters: %w", err)
	}
	state.DeadLetters = letters.CachedInfo().State.Msgs
	return state, nil
}
