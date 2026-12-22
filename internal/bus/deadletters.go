package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type DeadLetter struct {
	Sequence uint64
	At       time.Time
	Consumer string
	Subject  string
	Reason   string
	data     []byte
}

// EachDeadLetter goes from the oldest one to the newest.
func EachDeadLetter(ctx context.Context, js jetstream.JetStream, do func(DeadLetter) error) error {
	stream, err := js.Stream(ctx, DeadLetters)
	if err != nil {
		return fmt.Errorf("dead letters: %w", err)
	}
	state := stream.CachedInfo().State
	if state.Msgs == 0 {
		return nil
	}
	for seq := state.FirstSeq; seq <= state.LastSeq; seq++ {
		msg, err := stream.GetMsg(ctx, seq)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("dead letter %d: %w", seq, err)
		}
		letter := DeadLetter{
			Sequence: seq, At: msg.Time, Consumer: msg.Subject[len(deadLetterPrefix):],
			Subject: msg.Header.Get(headerSubject), Reason: msg.Header.Get(headerReason), data: msg.Data,
		}
		if err := do(letter); err != nil {
			return err
		}
	}
	return nil
}

// Replay puts a dead letter back on its stream, for all consumers, and removes it from the dead letters.
// The consumers that had handled it already do nothing with it.
func Replay(ctx context.Context, js jetstream.JetStream, letter DeadLetter) error {
	stream, err := js.Stream(ctx, DeadLetters)
	if err != nil {
		return fmt.Errorf("dead letters: %w", err)
	}
	// Without a message id: the stream may still remember the original one.
	if _, err := js.PublishMsg(ctx, &nats.Msg{Subject: letter.Subject, Data: letter.data}); err != nil {
		return fmt.Errorf("replay dead letter %d: %w", letter.Sequence, err)
	}
	if err := stream.DeleteMsg(ctx, letter.Sequence); err != nil {
		return fmt.Errorf("remove dead letter %d: %w", letter.Sequence, err)
	}
	return nil
}
