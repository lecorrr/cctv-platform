package bus

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/lecorrr/cctv-platform/internal/audit"
)

type Message struct {
	Subject string
	// A message with an id that the stream has seen in the last minutes is confirmed and dropped.
	ID   string
	Data []byte
}

// Publish returns when the stream has stored all messages. After an error some of them may be stored,
// so the caller sends all of them again with the same ids.
func Publish(ctx context.Context, js jetstream.JetStream, messages []Message) error {
	acks := make([]jetstream.PubAckFuture, 0, len(messages))
	for _, m := range messages {
		ack, err := js.PublishMsgAsync(&nats.Msg{Subject: m.Subject, Data: m.Data}, jetstream.WithMsgID(m.ID))
		if err != nil {
			return fmt.Errorf("publish to %s: %w", m.Subject, err)
		}
		acks = append(acks, ack)
	}
	for _, ack := range acks {
		select {
		case <-ack.Ok():
		case err := <-ack.Err():
			return fmt.Errorf("publish to %s: %w", ack.Msg().Subject, err)
		case <-ctx.Done():
			return fmt.Errorf("waiting for the stream to confirm: %w", ctx.Err())
		}
	}
	return nil
}

// PublishAuditHead keeps a copy of the audit log's head outside PostgreSQL.
func PublishAuditHead(ctx context.Context, js jetstream.JetStream, head audit.Head) error {
	data := append(binary.BigEndian.AppendUint64(nil, uint64(head.Seq)), head.Hash...)
	if _, err := js.Publish(ctx, auditHeadSubject, data); err != nil {
		return fmt.Errorf("publish the audit head: %w", err)
	}
	return nil
}

// LastAuditHead returns an empty head when none was published yet.
func LastAuditHead(ctx context.Context, js jetstream.JetStream) (audit.Head, error) {
	stream, err := js.Stream(ctx, AuditHeads)
	if err != nil {
		return audit.Head{}, fmt.Errorf("read the audit head: %w", err)
	}
	msg, err := stream.GetLastMsgForSubject(ctx, auditHeadSubject)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return audit.Head{}, nil
	}
	if err != nil {
		return audit.Head{}, fmt.Errorf("read the audit head: %w", err)
	}
	if len(msg.Data) <= 8 {
		return audit.Head{}, fmt.Errorf("read the audit head: the message has %d bytes", len(msg.Data))
	}
	return audit.Head{Seq: int64(binary.BigEndian.Uint64(msg.Data)), Hash: msg.Data[8:]}, nil
}
