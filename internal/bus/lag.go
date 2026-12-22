package bus

import (
	"context"
	"log/slog"
	"sync"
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

// lagWatch reports how far a consumer is behind. A stream that is full drops its oldest messages, also the ones
// that nobody has processed, and says nothing about it. This compares both ends and does say it.
type lagWatch struct {
	js       jetstream.JetStream
	consumer string
	log      *slog.Logger

	mu       sync.Mutex
	reported uint64
}

func (l *lagWatch) run(ctx context.Context) {
	for sleep(ctx, lagInterval) {
		if err := l.check(ctx); err != nil && ctx.Err() == nil {
			l.log.Warn("cannot read the consumer's state", "error", err)
		}
	}
}

func (l *lagWatch) check(ctx context.Context) error {
	consumer, err := l.js.Consumer(ctx, Detections, l.consumer)
	if err != nil {
		return err
	}
	stream, err := l.js.Stream(ctx, Detections)
	if err != nil {
		return err
	}
	info := consumer.CachedInfo()
	pending.WithLabelValues(l.consumer).Set(float64(info.NumPending + uint64(info.NumAckPending)))

	l.mu.Lock()
	defer l.mu.Unlock()
	accounted := max(info.AckFloor.Stream, l.reported)
	if first := stream.CachedInfo().State.FirstSeq; first > accounted+1 {
		missing := first - 1 - accounted
		l.reported = first - 1
		lost.WithLabelValues(l.consumer).Add(float64(missing))
		l.log.Error("the stream dropped messages before they were processed", "messages", missing)
	}
	return nil
}
