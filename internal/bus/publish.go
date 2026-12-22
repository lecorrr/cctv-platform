package bus

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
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

// PublishAuditHead keeps a copy of the newest audit record's number and hash outside PostgreSQL.
func PublishAuditHead(ctx context.Context, js jetstream.JetStream, seq int64, hash []byte) error {
	data := append(binary.BigEndian.AppendUint64(nil, uint64(seq)), hash...)
	if _, err := js.Publish(ctx, auditHeadSubject, data); err != nil {
		return fmt.Errorf("publish the audit head: %w", err)
	}
	return nil
}

// LastAuditHead returns 0 and nil when no head was published yet.
func LastAuditHead(ctx context.Context, js jetstream.JetStream) (int64, []byte, error) {
	stream, err := js.Stream(ctx, AuditHeads)
	if err != nil {
		return 0, nil, fmt.Errorf("read the audit head: %w", err)
	}
	msg, err := stream.GetLastMsgForSubject(ctx, auditHeadSubject)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, fmt.Errorf("read the audit head: %w", err)
	}
	if len(msg.Data) <= 8 {
		return 0, nil, fmt.Errorf("read the audit head: the message has %d bytes", len(msg.Data))
	}
	return int64(binary.BigEndian.Uint64(msg.Data)), msg.Data[8:], nil
}
