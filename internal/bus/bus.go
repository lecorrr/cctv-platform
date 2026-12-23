// Package bus connects the services through NATS JetStream.
package bus

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/detection"
)

type Config struct {
	URL      string `env:"NATS_URL,required"`
	User     string `env:"NATS_USER,required"`
	Password string `env:"NATS_PASSWORD,required,unset"`
}

// Connect keeps trying in the background, so a service starts and stays up while NATS is away.
func Connect(cfg Config, log *slog.Logger) (*nats.Conn, error) {
	nc, err := nats.Connect(cfg.URL,
		nats.Name(cfg.User),
		nats.UserInfo(cfg.User, cfg.Password),
		// Its own prefix, so that the server's permissions can keep others away from the replies.
		nats.CustomInboxPrefix("_INBOX_"+cfg.User),
		nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(time.Second),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) { log.Warn("NATS disconnected", "error", err) }),
		nats.ReconnectHandler(func(nc *nats.Conn) { log.Info("NATS connected", "server", nc.ConnectedUrlRedacted()) }),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { log.Error("NATS", "error", err) }),
	)
	if err != nil {
		return nil, fmt.Errorf("NATS: %w", err)
	}
	return nc, nil
}

func Ping(nc *nats.Conn) error {
	if !nc.IsConnected() {
		return fmt.Errorf("NATS: %s", nc.Status())
	}
	return nil
}

const (
	Detections  = "DETECTIONS"
	Alerts      = "ALERTS"
	AuditHeads  = "AUDIT_HEADS"
	DeadLetters = "DEAD_LETTERS"
	Progress    = "PROGRESS"

	IndexEvents  = "index-events"
	IndexVectors = "index-vectors"
	RaiseAlerts  = "raise-alerts"
	KeepVideos   = "keep-videos"

	// WatchlistChanged carries no data and is not stored: it only makes the alerter reload early.
	WatchlistChanged = "watchlist.v1.changed"
	auditHeadSubject = "audit.v1.head"
	deadLetterPrefix = "dlq.v1."
	progressPrefix   = "progress.v1."

	// A batch is redelivered when it is neither finished nor extended for this long, which takes a crash: a worker
	// that stops gives its batch back. Alerts cannot wait that long.
	ackWait      = time.Minute
	alertAckWait = 10 * time.Second
)

// Sizes are per installation, so they come from the configuration of the setup command.
type Sizes struct {
	DetectionsMaxAge   time.Duration `env:"DETECTIONS_MAX_AGE" envDefault:"72h"`
	DetectionsMaxBytes int64         `env:"DETECTIONS_MAX_BYTES" envDefault:"10737418240"`
}

func streams(sizes Sizes) []jetstream.StreamConfig {
	return []jetstream.StreamConfig{
		{
			Name:        Detections,
			Description: "Every reported detection. Kept after it is processed, so that an index can be rebuilt.",
			Subjects:    []string{detection.Subjects},
			MaxAge:      sizes.DetectionsMaxAge,
			MaxBytes:    sizes.DetectionsMaxBytes,
			Duplicates:  10 * time.Minute,
		},
		{
			Name:        Alerts,
			Description: "Alerts after every change. An operator's client that reconnects reads what it missed.",
			Subjects:    []string{alert.Subjects},
			MaxAge:      7 * 24 * time.Hour,
			Duplicates:  10 * time.Minute,
		},
		{
			Name:        AuditHeads,
			Description: "Copies of the newest audit record's hash, to notice records cut off the end of the log.",
			Subjects:    []string{auditHeadSubject},
			MaxAge:      366 * 24 * time.Hour,
			DenyDelete:  true,
			DenyPurge:   true,
		},
		{
			Name:        DeadLetters,
			Description: "Messages that a service could not process, with the reason in the headers.",
			Subjects:    []string{deadLetterPrefix + ">"},
			MaxAge:      30 * 24 * time.Hour,
		},
		{
			Name:              Progress,
			Description:       "The last detection that each consumer is done with, to notice detections dropped unread.",
			Subjects:          []string{progressPrefix + "*"},
			MaxMsgsPerSubject: 1,
		},
	}
}

// consumers are listed by the stream that they read.
func consumers() map[string][]jetstream.ConsumerConfig {
	return map[string][]jetstream.ConsumerConfig{
		Detections: {
			{Durable: IndexEvents, FilterSubject: detection.VehicleSubjects, AckWait: ackWait, MaxAckPending: 20_000},
			{Durable: IndexVectors, FilterSubject: detection.VehicleSubjects, AckWait: ackWait, MaxAckPending: 5_000},
			{Durable: RaiseAlerts, FilterSubject: detection.VehicleSubjects, AckWait: alertAckWait, MaxAckPending: 5_000},
		},
		Alerts: {
			// Alerts from before the first recording have no video, so it starts with the next one.
			{Durable: KeepVideos, FilterSubject: alert.ChangeSubjects, DeliverPolicy: jetstream.DeliverNewPolicy, AckWait: alertAckWait, MaxAckPending: 1_000},
		},
	}
}

// Rewind lets consumers of the detections go back to the first one that arrived after the given time, or to the oldest
// one, to fill a database that was lost or that is an older copy. What they handle again counts once. The services may
// keep running.
func Rewind(ctx context.Context, js jetstream.JetStream, since time.Time, names ...string) error {
	first, err := firstSince(ctx, js, since)
	if err != nil {
		return fmt.Errorf("find the first detection since %s: %w", since, err)
	}
	if first == 0 {
		return nil
	}
	for _, name := range names {
		if _, err := js.ResetConsumerToSequence(ctx, Detections, name, first); err != nil {
			return fmt.Errorf("consumer %s: %w", name, err)
		}
	}
	return nil
}

// firstSince returns 0 when nothing has arrived since then.
func firstSince(ctx context.Context, js jetstream.JetStream, since time.Time) (uint64, error) {
	look := jetstream.ConsumerConfig{
		AckPolicy: jetstream.AckNonePolicy, DeliverPolicy: jetstream.DeliverByStartTimePolicy, OptStartTime: &since, HeadersOnly: true,
		InactiveThreshold: time.Minute, MemoryStorage: true,
	}
	if since.IsZero() {
		look.DeliverPolicy, look.OptStartTime = jetstream.DeliverAllPolicy, nil
	}
	consumer, err := js.CreateConsumer(ctx, Detections, look)
	if err != nil {
		return 0, err
	}
	if consumer.CachedInfo().NumPending == 0 {
		return 0, nil
	}
	msg, err := consumer.Next(jetstream.FetchMaxWait(5 * time.Second))
	if err != nil {
		return 0, err
	}
	meta, err := msg.Metadata()
	if err != nil {
		return 0, err
	}
	return meta.Sequence.Stream, nil
}

// Setup creates or updates the streams and consumers. The services themselves have no right to.
func Setup(ctx context.Context, js jetstream.JetStream, sizes Sizes) error {
	for _, cfg := range streams(sizes) {
		if _, err := js.CreateOrUpdateStream(ctx, cfg); err != nil {
			return fmt.Errorf("stream %s: %w", cfg.Name, err)
		}
	}
	for stream, configs := range consumers() {
		for _, cfg := range configs {
			if _, err := js.CreateOrUpdateConsumer(ctx, stream, cfg); err != nil {
				return fmt.Errorf("consumer %s: %w", cfg.Durable, err)
			}
		}
	}
	return nil
}
