package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/techorionai/constellation-platform-go/audit"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	"github.com/techorionai/constellation-platform-go/outbox"
	"github.com/techorionai/constellation-platform-go/transaction"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/messages"
)

// MessagesDeps are the dependencies of the message store. WriteResult writes the
// events and the audit entries of an outcome in its own transaction, so the
// store needs the transactor and the two writers.
type MessagesDeps struct {
	Pool *pgxpool.Pool
	Tx   transaction.Transactor
	// Events writes the events in the transaction of the context.
	Events outbox.Writer
	// Audit writes the audit entries in the transaction of the context.
	Audit audit.Writer
	// Actor is the actor of the events. It is the service client.
	Actor outbox.Actor
	// NotifyEvents and NotifyAudit tell the relays about new rows. They run after
	// the commit. A nil value does nothing.
	NotifyEvents func()
	NotifyAudit  func()
}

// Messages is the PostgreSQL store of the messages.
type Messages struct {
	d MessagesDeps
}

var _ messages.Store = (*Messages)(nil)

// NewMessages makes the store.
func NewMessages(d MessagesDeps) (*Messages, error) {
	if d.Pool == nil || d.Tx == nil || d.Events == nil || d.Audit == nil {
		return nil, errors.New("make the message store: the pool, the transactor, and the writers are required")
	}
	if d.NotifyEvents == nil {
		d.NotifyEvents = func() {}
	}
	if d.NotifyAudit == nil {
		d.NotifyAudit = func() {}
	}
	return &Messages{d: d}, nil
}

// Unavailable tells whether err means that the store cannot serve requests.
func (r *Messages) Unavailable(err error) bool { return unavailable(err) }

const messageColumns = `id, sender_app, state, from_address, from_name, reply_to, subject, text_body, html_body,
	template_key, in_reply_to, references_ids, attempts, send_at, next_attempt_at, sent_at, failure_code,
	provider, provider_message_id, message_id_header, created_at, updated_at`

func scanMessage(row pgx.Row) (domain.Message, error) {
	var (
		m                                                        domain.Message
		id                                                       string
		fromName, replyTo, text, templateKey, inReplyTo, failure *string
		provider, providerID, header                             *string
		state                                                    string
	)
	err := row.Scan(&id, &m.SenderApp, &state, &m.From, &fromName, &replyTo, &m.Subject, &text, &m.HTML,
		&templateKey, &inReplyTo, &m.References, &m.Attempts, &m.SendAt, &m.NextAttemptAt, &m.SentAt, &failure,
		&provider, &providerID, &header, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return domain.Message{}, err
	}
	m.ID, m.State = domain.MessageID(id), domain.MessageState(state)
	m.FromName, m.Text, m.TemplateKey, m.InReplyTo, m.FailureCode = deref(fromName), deref(text), deref(templateKey), deref(inReplyTo), deref(failure)
	m.ReplyTo = domain.Address(deref(replyTo))
	m.Ref = domain.ProviderRef{Provider: deref(provider), ID: deref(providerID)}
	m.MessageIDHeader = deref(header)
	m.SendAt, m.NextAttemptAt, m.CreatedAt, m.UpdatedAt = m.SendAt.UTC(), m.NextAttemptAt.UTC(), m.CreatedAt.UTC(), m.UpdatedAt.UTC()
	if m.SentAt != nil {
		t := m.SentAt.UTC()
		m.SentAt = &t
	}
	return m, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// loadRecipients adds the recipients to the messages.
func loadRecipients(ctx context.Context, conn clientpg.Querier, ms []domain.Message) error {
	if len(ms) == 0 {
		return nil
	}
	ids := make([]string, len(ms))
	index := make(map[string]int, len(ms))
	for i, m := range ms {
		ids[i] = string(m.ID)
		index[string(m.ID)] = i
	}
	rows, err := conn.Query(ctx,
		`SELECT message_id, address, kind, state, bounce_type FROM message_recipients
		 WHERE message_id = ANY($1::uuid[]) ORDER BY message_id, position`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id, address, kind, state string
			bounce                   *string
		)
		if err := rows.Scan(&id, &address, &kind, &state, &bounce); err != nil {
			return err
		}
		i := index[id]
		ms[i].Recipients = append(ms[i].Recipients, domain.Recipient{
			Address: domain.Address(address), Kind: domain.RecipientKind(kind), State: domain.RecipientState(state), BounceType: deref(bounce),
		})
	}
	return rows.Err()
}

// Insert adds a message and its recipients.
func (r *Messages) Insert(ctx context.Context, m domain.Message) error {
	conn := clientpg.Conn(ctx, r.d.Pool)
	_, err := conn.Exec(ctx, `
		INSERT INTO messages (id, sender_app, state, from_address, from_name, reply_to, subject, text_body, html_body,
			template_key, in_reply_to, references_ids, attempts, send_at, next_attempt_at, sent_at, failure_code,
			provider, provider_message_id, message_id_header, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22)`,
		string(m.ID), m.SenderApp, string(m.State), string(m.From), nullable(m.FromName), nullable(string(m.ReplyTo)),
		m.Subject, m.Text, m.HTML, nullable(m.TemplateKey), nullable(m.InReplyTo), nilIfEmpty(m.References), m.Attempts,
		micro(m.SendAt), micro(m.NextAttemptAt), microPtr(m.SentAt), nullable(m.FailureCode),
		nullable(m.Ref.Provider), nullable(m.Ref.ID), nullable(m.MessageIDHeader), micro(m.CreatedAt), micro(m.UpdatedAt))
	if err != nil {
		return wrap("insert message", messages.ErrUnavailable, err)
	}
	batch := &pgx.Batch{}
	for i, rc := range m.Recipients {
		batch.Queue(`INSERT INTO message_recipients (message_id, position, address, address_lower, kind, state, bounce_type, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			string(m.ID), i, string(rc.Address), domain.AddressKey(string(rc.Address)), string(rc.Kind), string(rc.State),
			nullable(rc.BounceType), micro(m.UpdatedAt))
	}
	return wrap("insert recipients", messages.ErrUnavailable, sendBatch(ctx, conn, batch))
}

func sendBatch(ctx context.Context, conn clientpg.Querier, b *pgx.Batch) error {
	br := conn.SendBatch(ctx, b)
	for range b.Len() {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return err
		}
	}
	return br.Close()
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

func microPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := micro(*t)
	return &v
}

// LockForSend returns a message and locks its row. A message that another
// transaction has locked gives ErrBusy.
func (r *Messages) LockForSend(ctx context.Context, id domain.MessageID) (domain.Message, error) {
	conn := clientpg.Conn(ctx, r.d.Pool)
	m, err := scanMessage(conn.QueryRow(ctx, `SELECT `+messageColumns+` FROM messages WHERE id = $1 FOR UPDATE SKIP LOCKED`, string(id)))
	if errors.Is(err, pgx.ErrNoRows) {
		var one int
		if err := conn.QueryRow(ctx, `SELECT 1 FROM messages WHERE id = $1`, string(id)).Scan(&one); err != nil {
			return domain.Message{}, notFoundOr("lock message", messages.ErrUnavailable, messages.ErrNotFound, err)
		}
		return domain.Message{}, messages.ErrBusy
	}
	if err != nil {
		return domain.Message{}, wrap("lock message", messages.ErrUnavailable, err)
	}
	out := []domain.Message{m}
	if err := loadRecipients(ctx, conn, out); err != nil {
		return domain.Message{}, wrap("load recipients", messages.ErrUnavailable, err)
	}
	return out[0], nil
}

// Get returns a message with its recipients.
func (r *Messages) Get(ctx context.Context, id domain.MessageID) (domain.Message, error) {
	conn := clientpg.Conn(ctx, r.d.Pool)
	m, err := scanMessage(conn.QueryRow(ctx, `SELECT `+messageColumns+` FROM messages WHERE id = $1`, string(id)))
	if err != nil {
		return domain.Message{}, notFoundOr("get message", messages.ErrUnavailable, messages.ErrNotFound, err)
	}
	out := []domain.Message{m}
	if err := loadRecipients(ctx, conn, out); err != nil {
		return domain.Message{}, wrap("load recipients", messages.ErrUnavailable, err)
	}
	return out[0], nil
}

// List returns a page of messages, newest first.
func (r *Messages) List(ctx context.Context, f messages.Filter, after *messages.Cursor, limit int) ([]domain.Message, error) {
	conn := clientpg.Conn(ctx, r.d.Pool)
	var (
		afterAt *time.Time
		afterID *string
	)
	if after != nil {
		t, id := micro(after.CreatedAt), string(after.ID)
		afterAt, afterID = &t, &id
	}
	rows, err := conn.Query(ctx, `SELECT `+messageColumns+` FROM messages
		WHERE ($1 = '' OR sender_app = $1) AND ($2 = '' OR state = $2)
		  AND ($3::timestamptz IS NULL OR created_at >= $3) AND ($4::timestamptz IS NULL OR created_at < $4)
		  AND ($5::timestamptz IS NULL OR (created_at, id) < ($5, $6::uuid))
		ORDER BY created_at DESC, id DESC LIMIT $7`,
		f.App, string(f.State), microPtr(f.CreatedFrom), microPtr(f.CreatedTo), afterAt, afterID, limit)
	if err != nil {
		return nil, wrap("list messages", messages.ErrUnavailable, err)
	}
	defer rows.Close()
	out := []domain.Message{}
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, wrap("scan message", messages.ErrUnavailable, err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list messages", messages.ErrUnavailable, err)
	}
	rows.Close()
	if err := loadRecipients(ctx, conn, out); err != nil {
		return nil, wrap("load recipients", messages.ErrUnavailable, err)
	}
	return out, nil
}

// Pending returns the messages that still need a send.
func (r *Messages) Pending(ctx context.Context, after domain.MessageID, limit int) ([]messages.Pending, error) {
	conn := clientpg.Conn(ctx, r.d.Pool)
	last := string(after)
	if last == "" {
		last = "00000000-0000-0000-0000-000000000000"
	}
	rows, err := conn.Query(ctx, `SELECT id, next_attempt_at FROM messages
		WHERE state IN ('queued', 'sending') AND id > $1::uuid ORDER BY id LIMIT $2`, last, limit)
	if err != nil {
		return nil, wrap("list pending messages", messages.ErrUnavailable, err)
	}
	defer rows.Close()
	var out []messages.Pending
	for rows.Next() {
		var (
			id  string
			due time.Time
		)
		if err := rows.Scan(&id, &due); err != nil {
			return nil, wrap("scan pending message", messages.ErrUnavailable, err)
		}
		out = append(out, messages.Pending{ID: domain.MessageID(id), Due: due.UTC()})
	}
	return out, wrap("list pending messages", messages.ErrUnavailable, rows.Err())
}

// DeleteBefore deletes at most limit messages with a send time before t. The
// recipients go with them.
func (r *Messages) DeleteBefore(ctx context.Context, t time.Time, limit int) ([]domain.MessageID, error) {
	rows, err := clientpg.Conn(ctx, r.d.Pool).Query(ctx, `
		DELETE FROM messages WHERE id IN (
			SELECT id FROM messages WHERE send_at < $1 AND state NOT IN ('queued', 'sending') ORDER BY send_at LIMIT $2)
		RETURNING id`, micro(t), limit)
	if err != nil {
		return nil, wrap("delete messages", messages.ErrUnavailable, err)
	}
	defer rows.Close()
	var out []domain.MessageID
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrap("scan deleted message", messages.ErrUnavailable, err)
		}
		out = append(out, domain.MessageID(id))
	}
	return out, wrap("delete messages", messages.ErrUnavailable, rows.Err())
}

// WriteResult writes the new state of a message and the rest of the outcome in
// one transaction. It joins the transaction of the context.
func (r *Messages) WriteResult(ctx context.Context, o domain.SendOutcome) error {
	return r.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		conn := clientpg.Conn(ctx, r.d.Pool)
		m := o.Message
		tag, err := conn.Exec(ctx, `
			UPDATE messages SET state = $2, attempts = $3, next_attempt_at = $4, sent_at = $5, failure_code = $6,
				provider = $7, provider_message_id = $8, message_id_header = $9, updated_at = $10
			WHERE id = $1 AND state IN ('queued', 'sending') AND attempts BETWEEN $3 - 1 AND $3`,
			string(m.ID), string(m.State), m.Attempts, micro(m.NextAttemptAt), microPtr(m.SentAt), nullable(m.FailureCode),
			nullable(m.Ref.Provider), nullable(m.Ref.ID), nullable(m.MessageIDHeader), micro(m.UpdatedAt))
		if err != nil {
			return wrap("update message", messages.ErrUnavailable, err)
		}
		if tag.RowsAffected() != 1 {
			// No row matched. The message does not exist, or it is final, or
			// another attempt has it now (decision D10).
			var exists bool
			if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM messages WHERE id = $1)`, string(m.ID)).Scan(&exists); err != nil {
				return wrap("check message", messages.ErrUnavailable, err)
			}
			if !exists {
				return messages.ErrNotFound
			}
			return messages.ErrStale
		}
		batch := &pgx.Batch{}
		for i, rc := range m.Recipients {
			batch.Queue(`UPDATE message_recipients SET state = $3, bounce_type = $4, updated_at = $5
				WHERE message_id = $1 AND position = $2`,
				string(m.ID), i, string(rc.State), nullable(rc.BounceType), micro(m.UpdatedAt))
		}
		if err := sendBatch(ctx, conn, batch); err != nil {
			return wrap("update recipients", messages.ErrUnavailable, err)
		}
		notes := o.Notes
		for _, s := range o.Suppressions {
			tag, err := conn.Exec(ctx, `
				INSERT INTO suppressions (id, address, address_lower, reason, message_id, created_at)
				VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (address_lower) DO NOTHING`,
				s.ID, s.Address, domain.AddressKey(s.Address), s.Reason, nullable(s.MessageID), micro(s.CreatedAt))
			if err != nil {
				return wrap("insert suppression", messages.ErrUnavailable, err)
			}
			if tag.RowsAffected() == 0 {
				// The address has a suppression. This suppression is not new, so
				// it gets no audit entry.
				notes = dropNote(notes, s.ID)
			}
		}
		if len(o.Events) > 0 {
			events := make([]outbox.Event, 0, len(o.Events))
			for _, e := range o.Events {
				events = append(events, outbox.Event{Type: e.Type, Subject: e.Subject(), Data: e.Data(), Actor: r.d.Actor})
			}
			if err := r.d.Events.Write(ctx, events...); err != nil {
				return fmt.Errorf("write the events: %w", err)
			}
			r.d.Tx.AfterCommit(ctx, func(context.Context) { r.d.NotifyEvents() })
		}
		if len(notes) > 0 {
			entries := make([]audit.Entry, 0, len(notes))
			for _, n := range notes {
				entries = append(entries, audit.Entry{
					Action: n.Action, Result: audit.Success, Target: &audit.Target{Type: n.TargetType, ID: n.TargetID},
					Summary: n.Summary, Details: n.Details, Time: micro(m.UpdatedAt),
				})
			}
			if err := r.d.Audit.Write(ctx, entries...); err != nil {
				return fmt.Errorf("write the audit entries: %w", err)
			}
			r.d.Tx.AfterCommit(ctx, func(context.Context) { r.d.NotifyAudit() })
		}
		return nil
	}, transaction.Name("write_send_result"))
}

func dropNote(notes []domain.AuditNote, targetID string) []domain.AuditNote {
	out := make([]domain.AuditNote, 0, len(notes))
	for _, n := range notes {
		if n.TargetID != targetID {
			out = append(out, n)
		}
	}
	return out
}
