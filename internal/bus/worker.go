package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const (
	firstRetry = 500 * time.Millisecond
	// Well under ackWait, so that a batch waiting for its next try is not handed to another worker.
	lastRetry = 15 * time.Second

	stopTimeout = 5 * time.Second

	headerReason   = "Cctv-Reason"
	headerSubject  = "Cctv-Subject"
	headerSequence = "Cctv-Stream-Sequence"
)

var (
	processed = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "consumer_messages_total", Help: "Messages finished, by result: done or dead_letter.",
	}, []string{"consumer", "result"})
	retries = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "consumer_retries_total", Help: "Batches that failed and were tried again.",
	}, []string{"consumer"})
	handleSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name: "consumer_batch_seconds", Help: "Time to handle one batch.", Buckets: prometheus.ExponentialBuckets(0.001, 3, 10),
	}, []string{"consumer"})
)

type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Permanent marks an error that comes from the data, so that trying again cannot help.
func Permanent(err error) error { return &permanentError{err} }

// Worker reads one consumer in batches. A batch is acknowledged when Handle returns nil. Until then it is
// tried again, however long the database is away. A message that can never be handled goes to the dead letters.
// A message may be handled twice, so Handle must be idempotent.
type Worker[T any] struct {
	JetStream jetstream.JetStream
	Stream    string
	Consumer  string
	BatchSize int
	// How long to wait for a full batch.
	MaxWait time.Duration
	Decode  func([]byte) (T, error)
	Handle  func(context.Context, []T) error
	Log     *slog.Logger
}

type received[T any] struct {
	msg  jetstream.Msg
	item T
}

func (w *Worker[T]) Run(ctx context.Context) error {
	log := w.Log.With("consumer", w.Consumer)
	watch := lagWatch{js: w.JetStream, stream: w.Stream, consumer: w.Consumer, log: log}
	go watch.run(ctx)

	var consumer jetstream.Consumer
	for {
		var err error
		if consumer == nil {
			if err = watch.check(ctx); err == nil {
				consumer, err = w.JetStream.Consumer(ctx, w.Stream, w.Consumer)
			}
		}
		if err == nil {
			err = w.next(ctx, consumer, log)
		}
		if ctx.Err() != nil {
			// It also pushes out what was given back last, which may still be in the buffer.
			last, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
			defer cancel()
			if err := watch.check(last); err != nil {
				log.Warn("cannot save the progress", "error", err)
			}
			return nil
		}
		if err != nil {
			log.Warn("cannot read the stream", "error", err)
			consumer = nil
			if !sleep(ctx, time.Second) {
				return nil
			}
		}
	}
}

func (w *Worker[T]) next(ctx context.Context, consumer jetstream.Consumer, log *slog.Logger) error {
	fetched, err := consumer.Fetch(w.BatchSize, jetstream.FetchMaxWait(w.MaxWait))
	if err != nil {
		return fmt.Errorf("fetch: %w", err)
	}
	batch := make([]received[T], 0, w.BatchSize)
	for msg := range fetched.Messages() {
		item, err := w.Decode(msg.Data())
		if err != nil {
			w.bury(ctx, msg, fmt.Errorf("decode: %w", err), log)
			continue
		}
		batch = append(batch, received[T]{msg, item})
	}
	if len(batch) > 0 {
		w.process(ctx, batch, log)
	}
	if err := fetched.Error(); err != nil && !errors.Is(err, nats.ErrTimeout) {
		return fmt.Errorf("fetch: %w", err)
	}
	return nil
}

func (w *Worker[T]) process(ctx context.Context, batch []received[T], log *slog.Logger) {
	items := make([]T, len(batch))
	for i, r := range batch {
		items[i] = r.item
	}
	for delay := firstRetry; ; delay = min(2*delay, lastRetry) {
		start := time.Now()
		err := w.Handle(ctx, items)
		handleSeconds.WithLabelValues(w.Consumer).Observe(time.Since(start).Seconds())
		if err == nil {
			w.acknowledge(ctx, batch, log)
			return
		}
		if ctx.Err() != nil {
			w.giveBack(batch, log)
			return
		}
		if _, permanent := errors.AsType[*permanentError](err); permanent {
			if len(batch) == 1 {
				w.bury(ctx, batch[0].msg, err, log)
				return
			}
			// One bad message spoils the batch: halve it until that message is alone.
			half := len(batch) / 2
			w.process(ctx, batch[:half], log)
			w.process(ctx, batch[half:], log)
			return
		}
		retries.WithLabelValues(w.Consumer).Inc()
		log.Warn("batch failed, trying again", "error", err, "messages", len(batch), "wait", delay)
		for _, r := range batch {
			if err := r.msg.InProgress(); err != nil {
				log.Warn("cannot extend a message", "error", err)
				break
			}
		}
		if !sleep(ctx, delay/2+rand.N(delay/2)) {
			w.giveBack(batch, log)
			return
		}
	}
}

func (w *Worker[T]) acknowledge(ctx context.Context, batch []received[T], log *slog.Logger) {
	// The work is done, so a stop does not interrupt this.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	for i, r := range batch {
		var err error
		if i < len(batch)-1 {
			err = r.msg.Ack()
		} else {
			err = r.msg.DoubleAck(ctx) // the server confirms the last one, and with it those before
		}
		if err != nil {
			// The messages come again, and handling them twice changes nothing.
			log.Warn("cannot acknowledge", "error", err)
			return
		}
	}
	processed.WithLabelValues(w.Consumer, "done").Add(float64(len(batch)))
}

// giveBack lets the next worker have the batch at once. Otherwise it would come only when the time to acknowledge is over.
func (w *Worker[T]) giveBack(batch []received[T], log *slog.Logger) {
	for _, r := range batch {
		if err := r.msg.Nak(); err != nil {
			log.Warn("cannot give a message back", "error", err)
			return
		}
	}
}

func (w *Worker[T]) bury(ctx context.Context, msg jetstream.Msg, reason error, log *slog.Logger) {
	meta, err := msg.Metadata()
	if err != nil {
		log.Error("message without metadata", "error", err)
		return
	}
	sequence := strconv.FormatUint(meta.Sequence.Stream, 10)
	dead := &nats.Msg{Subject: deadLetterPrefix + w.Consumer, Data: msg.Data(), Header: nats.Header{
		headerReason: {reason.Error()}, headerSubject: {msg.Subject()}, headerSequence: {sequence},
	}}
	if _, err := w.JetStream.PublishMsg(ctx, dead, jetstream.WithMsgID(w.Consumer+":"+sequence)); err != nil {
		log.Error("cannot store a dead letter, the message stays in the stream", "sequence", sequence, "error", err)
		return
	}
	if err := msg.TermWithReason("dead letter"); err != nil {
		log.Warn("cannot end a message", "sequence", sequence, "error", err)
		return
	}
	processed.WithLabelValues(w.Consumer, "dead_letter").Inc()
	log.Error("message moved to the dead letters", "sequence", sequence, "reason", reason)
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
