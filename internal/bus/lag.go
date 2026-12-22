package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const lagInterval = 15 * time.Second

var (
	pending = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "consumer_pending_messages", Help: "Messages that wait to be processed.",
	}, []string{"consumer"})
	lost = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "consumer_lost_messages_total",
		Help: "Messages that the stream dropped by age or size before this consumer finished them.",
	}, []string{"consumer"})
)

// lagWatch reports how far a consumer is behind, and what it will never see: a full stream drops its oldest messages,
// also those that nobody has processed, and says nothing about it. The consumer's own position does not tell either,
// because the server moves it along with the stream. So the position is also kept as a message in a stream of its own,
// and a gap between it and the oldest detection is a loss.
type lagWatch struct {
	js       jetstream.JetStream
	stream   string
	consumer string
	log      *slog.Logger
}

func (l *lagWatch) run(ctx context.Context) {
	for sleep(ctx, lagInterval) {
		if err := l.check(ctx); err != nil && ctx.Err() == nil {
			l.log.Warn("cannot check for lost messages", "error", err)
		}
	}
}

func (l *lagWatch) check(ctx context.Context) error {
	// The stream comes first, so that the consumer is not blamed for messages that arrive in between.
	stream, err := l.js.Stream(ctx, l.stream)
	if err != nil {
		return err
	}
	consumer, err := l.js.Consumer(ctx, l.stream, l.consumer)
	if err != nil {
		return err
	}
	state, info := stream.CachedInfo().State, consumer.CachedInfo()
	pending.WithLabelValues(l.consumer).Set(float64(info.NumPending + uint64(info.NumAckPending)))
	if l.stream != Detections {
		return nil // only that one has a limit on its size, the others keep their messages for a week and longer
	}

	done, revision, err := l.progress(ctx)
	if err != nil {
		return err
	}
	gone := max(state.FirstSeq, 1) - 1
	now := max(info.AckFloor.Stream, gone)
	if info.NumPending == 0 && info.NumAckPending == 0 {
		now = max(now, state.LastSeq) // also past messages of other kinds, which are none of its business
	}
	if now <= done {
		return nil
	}
	// Of several instances that notice the same loss, the first one to save reports it.
	_, err = l.js.Publish(ctx, progressPrefix+l.consumer, []byte(strconv.FormatUint(now, 10)),
		jetstream.WithExpectLastSequencePerSubject(revision))
	if err != nil {
		return fmt.Errorf("save the progress: %w", err)
	}
	if gone > done {
		lost.WithLabelValues(l.consumer).Add(float64(gone - done))
		l.log.Error("the stream dropped messages before they were processed", "messages", gone-done)
	}
	return nil
}

// progress returns the last message that this consumer is done with, and the revision of that record.
func (l *lagWatch) progress(ctx context.Context) (done, revision uint64, err error) {
	stream, err := l.js.Stream(ctx, Progress)
	if err != nil {
		return 0, 0, err
	}
	msg, err := stream.GetLastMsgForSubject(ctx, progressPrefix+l.consumer)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	done, err = strconv.ParseUint(string(msg.Data), 10, 64)
	return done, msg.Sequence, err
}
