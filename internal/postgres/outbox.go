package postgres

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/exchange"
	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
)

const (
	outboxLock  = 7_301_002
	outboxBatch = 100
)

// addToOutbox stores the alert's new state beside the change itself, so that a change is published
// exactly when it was committed, also when NATS is away at that moment.
func addToOutbox(ctx context.Context, tx pgx.Tx, a alert.Alert) error {
	return writeOutbox(ctx, tx, a.Subject(), a.MessageID(), a.ToProto())
}

func writeOutbox(ctx context.Context, tx pgx.Tx, subject, id string, msg proto.Message) error {
	payload, err := proto.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode %s: %w", subject, err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO outbox (subject, message_id, payload) VALUES ($1, $2, $3)`, subject, id, payload)
	if err != nil {
		return fmt.Errorf("write outbox: %w", err)
	}
	return nil
}

// addSiteAlertToOutbox announces a change that a site has reported.
func addSiteAlertToOutbox(ctx context.Context, tx pgx.Tx, siteID uuid.UUID, a exchange.Alert) error {
	return writeOutbox(ctx, tx, alert.SiteSubject(siteID), alert.SiteMessageID(siteID, a.ID, a.Version), &eventsv1.SiteAlertChanged{
		SiteId: siteID.String(), AlertId: a.ID.String(), Version: int32(a.Version),
	})
}

type OutboxMessage struct {
	id        int64
	Subject   string
	MessageID string
	Payload   []byte
}

// PublishOutbox hands the oldest messages to publish and deletes them once it returns without an error.
// It returns how many there were. One process at a time does this, which keeps the messages in order.
func (s *Store) PublishOutbox(ctx context.Context, publish func([]OutboxMessage) error) (int, error) {
	count := 0
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var mine bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, outboxLock).Scan(&mine); err != nil {
			return fmt.Errorf("lock the outbox: %w", err)
		}
		if !mine {
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT id, subject, message_id, payload FROM outbox ORDER BY id LIMIT $1`, outboxBatch)
		if err != nil {
			return fmt.Errorf("read outbox: %w", err)
		}
		messages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OutboxMessage, error) {
			var m OutboxMessage
			err := row.Scan(&m.id, &m.Subject, &m.MessageID, &m.Payload)
			return m, err
		})
		if err != nil {
			return fmt.Errorf("read outbox: %w", err)
		}
		if len(messages) == 0 {
			return nil
		}
		if err := publish(messages); err != nil {
			return err
		}
		ids := make([]int64, len(messages))
		for i, m := range messages {
			ids[i] = m.id
		}
		if _, err := tx.Exec(ctx, `DELETE FROM outbox WHERE id = ANY($1)`, ids); err != nil {
			return fmt.Errorf("empty the outbox: %w", err)
		}
		count = len(messages)
		return nil
	})
	return count, err
}
