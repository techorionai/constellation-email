package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/senderrules"
)

// senderRuleIndex is the name of the unique constraint of the app, the kind, and
// the value.
const senderRuleIndex = "sender_rules_app_kind_value_key"

// SenderRules is the PostgreSQL repository of the sender rules.
type SenderRules struct {
	pool *pgxpool.Pool
}

var _ senderrules.Repository = (*SenderRules)(nil)

// NewSenderRules makes the repository.
func NewSenderRules(pool *pgxpool.Pool) *SenderRules { return &SenderRules{pool: pool} }

// Unavailable tells whether err means that the store cannot serve requests.
func (r *SenderRules) Unavailable(err error) bool { return unavailable(err) }

const senderRuleColumns = `id, app, kind, value, created_at`

func scanSenderRule(row pgx.Row) (domain.SenderRule, error) {
	var s domain.SenderRule
	if err := row.Scan(&s.ID, &s.App, &s.Kind, &s.Value, &s.CreatedAt); err != nil {
		return domain.SenderRule{}, err
	}
	s.CreatedAt = s.CreatedAt.UTC()
	return s, nil
}

// Insert adds a rule. It joins the transaction in the context.
func (r *SenderRules) Insert(ctx context.Context, s domain.SenderRule) error {
	_, err := clientpg.Conn(ctx, r.pool).Exec(ctx, `
		INSERT INTO sender_rules (id, app, kind, value, created_at) VALUES ($1, $2, $3, $4, $5)`,
		s.ID, s.App, s.Kind, s.Value, micro(s.CreatedAt))
	switch {
	case err == nil:
		return nil
	case violates(err, senderRuleIndex):
		return senderrules.ErrExists
	default:
		return wrap("insert sender rule", senderrules.ErrUnavailable, err)
	}
}

// Delete removes a rule and returns it.
func (r *SenderRules) Delete(ctx context.Context, id string) (domain.SenderRule, error) {
	s, err := scanSenderRule(clientpg.Conn(ctx, r.pool).QueryRow(ctx,
		`DELETE FROM sender_rules WHERE id = $1 RETURNING `+senderRuleColumns, id))
	if err != nil {
		return domain.SenderRule{}, notFoundOr("delete sender rule", senderrules.ErrUnavailable, senderrules.ErrNotFound, err)
	}
	return s, nil
}

// List returns a page of rules, newest first.
func (r *SenderRules) List(ctx context.Context, f senderrules.Filter, after *senderrules.Cursor, limit int) ([]domain.SenderRule, error) {
	var (
		rows pgx.Rows
		err  error
	)
	conn := clientpg.Conn(ctx, r.pool)
	// The filter and the cursor are optional. $1 = '' means no app filter.
	if after == nil {
		rows, err = conn.Query(ctx,
			`SELECT `+senderRuleColumns+` FROM sender_rules WHERE ($1 = '' OR app = $1)
			 ORDER BY created_at DESC, id DESC LIMIT $2`, f.App, limit)
	} else {
		rows, err = conn.Query(ctx,
			`SELECT `+senderRuleColumns+` FROM sender_rules WHERE ($1 = '' OR app = $1) AND (created_at, id) < ($2, $3)
			 ORDER BY created_at DESC, id DESC LIMIT $4`, f.App, micro(after.CreatedAt), after.ID, limit)
	}
	if err != nil {
		return nil, wrap("list sender rules", senderrules.ErrUnavailable, err)
	}
	defer rows.Close()
	out := []domain.SenderRule{}
	for rows.Next() {
		s, err := scanSenderRule(rows)
		if err != nil {
			return nil, wrap("scan sender rule", senderrules.ErrUnavailable, err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list sender rules", senderrules.ErrUnavailable, err)
	}
	return out, nil
}
