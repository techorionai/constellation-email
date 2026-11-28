package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/suppressions"
)

// suppressionIndex is the name of the unique constraint of the address in lower
// case.
const suppressionIndex = "suppressions_address_lower_key"

// Suppressions is the PostgreSQL repository of the suppressions.
type Suppressions struct {
	pool *pgxpool.Pool
}

var _ suppressions.Repository = (*Suppressions)(nil)

// NewSuppressions makes the repository.
func NewSuppressions(pool *pgxpool.Pool) *Suppressions { return &Suppressions{pool: pool} }

// Unavailable tells whether err means that the store cannot serve requests.
func (r *Suppressions) Unavailable(err error) bool { return unavailable(err) }

const suppressionColumns = `id, address, reason, message_id, created_at`

func scanSuppression(row pgx.Row) (domain.Suppression, error) {
	var (
		s   domain.Suppression
		mid *string
	)
	if err := row.Scan(&s.ID, &s.Address, &s.Reason, &mid, &s.CreatedAt); err != nil {
		return domain.Suppression{}, err
	}
	if mid != nil {
		s.MessageID = *mid
	}
	s.CreatedAt = s.CreatedAt.UTC()
	return s, nil
}

// Insert adds a suppression. It joins the transaction in the context.
func (r *Suppressions) Insert(ctx context.Context, s domain.Suppression) error {
	var mid *string
	if s.MessageID != "" {
		mid = &s.MessageID
	}
	_, err := clientpg.Conn(ctx, r.pool).Exec(ctx, `
		INSERT INTO suppressions (id, address, address_lower, reason, message_id, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		s.ID, s.Address, domain.AddressKey(s.Address), s.Reason, mid, micro(s.CreatedAt))
	switch {
	case err == nil:
		return nil
	case violates(err, suppressionIndex):
		return suppressions.ErrExists
	default:
		return wrap("insert suppression", suppressions.ErrUnavailable, err)
	}
}

// Delete removes a suppression and returns it.
func (r *Suppressions) Delete(ctx context.Context, id string) (domain.Suppression, error) {
	s, err := scanSuppression(clientpg.Conn(ctx, r.pool).QueryRow(ctx,
		`DELETE FROM suppressions WHERE id = $1 RETURNING `+suppressionColumns, id))
	if err != nil {
		return domain.Suppression{}, notFoundOr("delete suppression", suppressions.ErrUnavailable, suppressions.ErrNotFound, err)
	}
	return s, nil
}

// FindByAddress returns the suppression of an address in lower case.
func (r *Suppressions) FindByAddress(ctx context.Context, addressLower string) (domain.Suppression, error) {
	s, err := scanSuppression(clientpg.Conn(ctx, r.pool).QueryRow(ctx,
		`SELECT `+suppressionColumns+` FROM suppressions WHERE address_lower = $1`, addressLower))
	if err != nil {
		return domain.Suppression{}, notFoundOr("find suppression", suppressions.ErrUnavailable, suppressions.ErrNotFound, err)
	}
	return s, nil
}

// List returns a page of suppressions, newest first.
func (r *Suppressions) List(ctx context.Context, f suppressions.Filter, after *suppressions.Cursor, limit int) ([]domain.Suppression, error) {
	var (
		rows pgx.Rows
		err  error
	)
	conn := clientpg.Conn(ctx, r.pool)
	// $1 = '' means no reason filter.
	if after == nil {
		rows, err = conn.Query(ctx,
			`SELECT `+suppressionColumns+` FROM suppressions WHERE ($1 = '' OR reason = $1)
			 ORDER BY created_at DESC, id DESC LIMIT $2`, f.Reason, limit)
	} else {
		rows, err = conn.Query(ctx,
			`SELECT `+suppressionColumns+` FROM suppressions WHERE ($1 = '' OR reason = $1) AND (created_at, id) < ($2, $3)
			 ORDER BY created_at DESC, id DESC LIMIT $4`, f.Reason, micro(after.CreatedAt), after.ID, limit)
	}
	if err != nil {
		return nil, wrap("list suppressions", suppressions.ErrUnavailable, err)
	}
	defer rows.Close()
	out := []domain.Suppression{}
	for rows.Next() {
		s, err := scanSuppression(rows)
		if err != nil {
			return nil, wrap("scan suppression", suppressions.ErrUnavailable, err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list suppressions", suppressions.ErrUnavailable, err)
	}
	return out, nil
}
