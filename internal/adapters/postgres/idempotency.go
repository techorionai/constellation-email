package postgres

import (
	"bytes"
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/idempotency"
)

// lockNotAvailable is the PostgreSQL error code of a lock that the session could
// not get in the time of lock_timeout.
const lockNotAvailable = "55P03"

// Idempotency is the PostgreSQL store of the idempotency keys.
type Idempotency struct {
	pool *pgxpool.Pool
}

var _ idempotency.Store = (*Idempotency)(nil)

// NewIdempotency makes the store.
func NewIdempotency(pool *pgxpool.Pool) *Idempotency { return &Idempotency{pool: pool} }

// Unavailable tells whether err means that the store cannot serve requests.
func (r *Idempotency) Unavailable(err error) bool { return unavailable(err) }

// Insert adds the key in the transaction of the context. A key that another
// transaction inserted and did not commit makes the insert wait for the commit.
// The wait has a limit of 1 second. After it, the result is InProgress.
func (r *Idempotency) Insert(ctx context.Context, k idempotency.Key, hash []byte, id domain.MessageID) (idempotency.Result, domain.MessageID, error) {
	conn := clientpg.Conn(ctx, r.pool)
	if _, err := conn.Exec(ctx, `SET LOCAL lock_timeout = '1s'`); err != nil {
		return "", "", wrap("set the lock timeout", idempotency.ErrUnavailable, err)
	}
	tag, err := conn.Exec(ctx, `
		INSERT INTO idempotency_keys (app, key, request_hash, message_id, created_at)
		VALUES ($1, $2, $3, $4, now()) ON CONFLICT (app, key) DO NOTHING`,
		k.App, k.Key, hash, string(id))
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && pgErr.Code == lockNotAvailable:
		return idempotency.InProgress, "", nil
	case err != nil:
		return "", "", wrap("insert idempotency key", idempotency.ErrUnavailable, err)
	case tag.RowsAffected() == 1:
		return idempotency.Inserted, id, nil
	}
	var (
		stored []byte
		first  string
	)
	err = conn.QueryRow(ctx, `SELECT request_hash, message_id FROM idempotency_keys WHERE app = $1 AND key = $2`, k.App, k.Key).Scan(&stored, &first)
	if errors.Is(err, pgx.ErrNoRows) {
		// The retention job deleted the key between the two statements.
		return idempotency.InProgress, "", nil
	}
	if err != nil {
		return "", "", wrap("read idempotency key", idempotency.ErrUnavailable, err)
	}
	if bytes.Equal(stored, hash) {
		return idempotency.SameRequest, domain.MessageID(first), nil
	}
	return idempotency.OtherRequest, domain.MessageID(first), nil
}
