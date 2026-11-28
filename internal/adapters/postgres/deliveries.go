package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/deliveries"
)

// Deliveries is the PostgreSQL store of the delivery notifications.
type Deliveries struct {
	pool *pgxpool.Pool
}

var _ deliveries.Store = (*Deliveries)(nil)

// NewDeliveries makes the store.
func NewDeliveries(pool *pgxpool.Pool) *Deliveries { return &Deliveries{pool: pool} }

// Unavailable tells whether err means that the store cannot serve requests.
func (r *Deliveries) Unavailable(err error) bool { return unavailable(err) }

// Record keeps the ID of a notification. It joins the transaction in the
// context.
func (r *Deliveries) Record(ctx context.Context, provider, notificationID string, receivedAt time.Time) (bool, error) {
	tag, err := clientpg.Conn(ctx, r.pool).Exec(ctx, `
		INSERT INTO provider_notifications (provider, notification_id, received_at) VALUES ($1, $2, $3)
		ON CONFLICT (provider, notification_id) DO NOTHING`, provider, notificationID, micro(receivedAt))
	if err != nil {
		return false, wrap("record notification", deliveries.ErrUnavailable, err)
	}
	return tag.RowsAffected() == 1, nil
}

// LockMessage returns the message with the provider reference and locks its row.
func (r *Deliveries) LockMessage(ctx context.Context, ref domain.ProviderRef) (domain.Message, error) {
	conn := clientpg.Conn(ctx, r.pool)
	m, err := scanMessage(conn.QueryRow(ctx,
		`SELECT `+messageColumns+` FROM messages WHERE provider = $1 AND provider_message_id = $2 ORDER BY created_at DESC LIMIT 1 FOR UPDATE`,
		ref.Provider, ref.ID))
	if err != nil {
		return domain.Message{}, notFoundOr("lock message", deliveries.ErrUnavailable, deliveries.ErrNotFound, err)
	}
	out := []domain.Message{m}
	if err := loadRecipients(ctx, conn, out); err != nil {
		return domain.Message{}, wrap("load recipients", deliveries.ErrUnavailable, err)
	}
	return out[0], nil
}

// WriteRecipients writes the state and the bounce type of each recipient.
func (r *Deliveries) WriteRecipients(ctx context.Context, m domain.Message) error {
	conn := clientpg.Conn(ctx, r.pool)
	batch := &pgx.Batch{}
	for i, rc := range m.Recipients {
		batch.Queue(`UPDATE message_recipients SET state = $3, bounce_type = $4, updated_at = $5
			WHERE message_id = $1 AND position = $2`,
			string(m.ID), i, string(rc.State), nullable(rc.BounceType), micro(m.UpdatedAt))
	}
	if err := sendBatch(ctx, conn, batch); err != nil {
		return wrap("update recipients", deliveries.ErrUnavailable, err)
	}
	if _, err := conn.Exec(ctx, `UPDATE messages SET updated_at = $2 WHERE id = $1`, string(m.ID), micro(m.UpdatedAt)); err != nil {
		return wrap("update message", deliveries.ErrUnavailable, err)
	}
	return nil
}

// AddSuppression adds the suppression if the address has none.
func (r *Deliveries) AddSuppression(ctx context.Context, s domain.Suppression) (bool, error) {
	tag, err := clientpg.Conn(ctx, r.pool).Exec(ctx, `
		INSERT INTO suppressions (id, address, address_lower, reason, message_id, created_at)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (address_lower) DO NOTHING`,
		s.ID, s.Address, domain.AddressKey(s.Address), s.Reason, nullable(s.MessageID), micro(s.CreatedAt))
	if err != nil {
		return false, wrap("insert suppression", deliveries.ErrUnavailable, err)
	}
	return tag.RowsAffected() == 1, nil
}
