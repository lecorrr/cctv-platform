package bus

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"
)

// StreamReport is a stream with everything that reads it. It holds no message.
type StreamReport struct {
	Stream    *jetstream.StreamInfo     `json:"stream"`
	Consumers []*jetstream.ConsumerInfo `json:"consumers"`
}

func Diagnose(ctx context.Context, js jetstream.JetStream) ([]StreamReport, error) {
	var found []StreamReport
	streams := js.ListStreams(ctx)
	for info := range streams.Info() {
		report := StreamReport{Stream: info}
		stream, err := js.Stream(ctx, info.Config.Name)
		if err != nil {
			return found, fmt.Errorf("stream %s: %w", info.Config.Name, err)
		}
		consumers := stream.ListConsumers(ctx)
		for c := range consumers.Info() {
			report.Consumers = append(report.Consumers, c)
		}
		if err := consumers.Err(); err != nil {
			return found, fmt.Errorf("consumers of %s: %w", info.Config.Name, err)
		}
		found = append(found, report)
	}
	return found, streams.Err()
}
