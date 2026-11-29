package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inbound"
)

// Inbound is the PostgreSQL store of the inbound messages.
type Inbound struct {
	pool *pgxpool.Pool
}

var _ inbound.Store = (*Inbound)(nil)

// NewInbound makes the store.
func NewInbound(pool *pgxpool.Pool) *Inbound { return &Inbound{pool: pool} }

// Unavailable tells whether err means that the store cannot serve requests.
func (r *Inbound) Unavailable(err error) bool { return unavailable(err) }

// headerDoc is the JSON form of the header data of a parsed message.
type headerDoc struct {
	From          []domain.InboundMailbox `json:"from,omitempty"`
	Sender        []domain.InboundMailbox `json:"sender,omitempty"`
	ReplyTo       []domain.InboundMailbox `json:"replyTo,omitempty"`
	To            []domain.InboundMailbox `json:"to,omitempty"`
	Cc            []domain.InboundMailbox `json:"cc,omitempty"`
	Subject       string                  `json:"subject,omitempty"`
	Date          *time.Time              `json:"date,omitempty"`
	MessageID     string                  `json:"messageId,omitempty"`
	InReplyTo     string                  `json:"inReplyTo,omitempty"`
	References    []string                `json:"references,omitempty"`
	AutoSubmitted bool                    `json:"autoSubmitted"`
	IsReply       bool                    `json:"isReply"`
	HasText       bool                    `json:"hasText"`
	HasHTML       bool                    `json:"hasHtml"`
	TextTruncated bool                    `json:"textTruncated"`
	HTMLTruncated bool                    `json:"htmlTruncated"`
}

type refDoc struct {
	Provider string `json:"p"`
	Location string `json:"l"`
}

func marshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		// The values are plain structs, maps, and slices of strings and numbers.
		panic(err)
	}
	return b
}

func addresses(in []domain.Address) []string {
	out := make([]string, len(in))
	for i, a := range in {
		out[i] = string(a)
	}
	return out
}

func toAddresses(in []string) []domain.Address {
	out := make([]domain.Address, len(in))
	for i, a := range in {
		out[i] = domain.Address(a)
	}
	return out
}

// Insert stores a pending row. It joins the transaction in the context.
func (r *Inbound) Insert(ctx context.Context, n inbound.New) (bool, error) {
	var raw []byte
	var ref *string
	size := int64(0)
	switch {
	case n.Receipt.Content.Ref != nil:
		s := string(marshal(refDoc{Provider: n.Receipt.Content.Ref.Provider, Location: n.Receipt.Content.Ref.Location}))
		ref = &s
	default:
		raw = n.Receipt.Content.Raw
		size = int64(len(raw))
	}
	tag, err := clientpg.Conn(ctx, r.pool).Exec(ctx, `
		INSERT INTO inbound_messages (id, provider, provider_message_id, notification_id, state, attempts, next_attempt_at,
			received_at, content_ref, raw, size_bytes, recipients, verdicts)
		VALUES ($1, $2, $3, $4, 'pending', 0, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (provider, provider_message_id) DO NOTHING`,
		n.ID, n.Receipt.ProviderRef.Provider, n.Receipt.ProviderRef.ID, n.Receipt.NotificationID, micro(n.Now),
		micro(n.Receipt.ReceivedAt), ref, raw, size, marshal(addresses(n.Receipt.Recipients)), marshal(n.Receipt.Verdicts))
	if err != nil {
		return false, wrap("insert inbound message", inbound.ErrUnavailable, err)
	}
	return tag.RowsAffected() == 1, nil
}

// Claim takes one due row with one statement. The row lock is held only inside
// the statement, so no connection stays in a transaction while the processor
// reads the content.
func (r *Inbound) Claim(ctx context.Context, now time.Time, lease time.Duration, maxAttempts int) (inbound.Claim, error) {
	var (
		c                    inbound.Claim
		refText              *string
		recipients, verdicts []byte
		id                   uuid.UUID
	)
	if maxAttempts > 0 {
		// A due row with no attempts left is a row that stopped the process in each
		// attempt. It fails here and does not come back.
		if _, err := clientpg.Conn(ctx, r.pool).Exec(ctx, `
			UPDATE inbound_messages SET state = 'failed', failure_code = $3, raw = NULL
			WHERE state = 'pending' AND next_attempt_at <= $1 AND attempts >= $2`,
			micro(now), maxAttempts, domain.InboundFetchFailed); err != nil {
			return inbound.Claim{}, wrap("fail inbound messages with no attempts left", inbound.ErrUnavailable, err)
		}
	}
	err := clientpg.Conn(ctx, r.pool).QueryRow(ctx, `
		UPDATE inbound_messages SET attempts = attempts + 1, next_attempt_at = $2
		WHERE id = (SELECT id FROM inbound_messages WHERE state = 'pending' AND next_attempt_at <= $1
			ORDER BY next_attempt_at, id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id, provider, provider_message_id, attempts, received_at, raw, content_ref, verdicts, recipients`,
		micro(now), micro(now.Add(lease))).
		Scan(&id, &c.Provider, &c.ProviderMessageID, &c.Attempts, &c.ReceivedAt, &c.Raw, &refText, &verdicts, &recipients)
	if errors.Is(err, pgx.ErrNoRows) {
		return inbound.Claim{}, inbound.ErrNoWork
	}
	if err != nil {
		return inbound.Claim{}, wrap("claim inbound message", inbound.ErrUnavailable, err)
	}
	c.ID, c.ReceivedAt = id.String(), c.ReceivedAt.UTC()
	if refText != nil {
		var d refDoc
		if err := json.Unmarshal([]byte(*refText), &d); err != nil {
			return inbound.Claim{}, fmt.Errorf("read the content reference: %w", err)
		}
		c.Ref = &domain.ContentRef{Provider: d.Provider, Location: d.Location}
		c.Raw = nil
	}
	if err := json.Unmarshal(verdicts, &c.Verdicts); err != nil {
		return inbound.Claim{}, fmt.Errorf("read the verdicts: %w", err)
	}
	var rs []string
	if err := json.Unmarshal(recipients, &rs); err != nil {
		return inbound.Claim{}, fmt.Errorf("read the recipients: %w", err)
	}
	c.Recipients = toAddresses(rs)
	return c, nil
}

// Store writes the parsed form of a claimed row.
func (r *Inbound) Store(ctx context.Context, c inbound.Claim, res inbound.Result, now time.Time) (bool, error) {
	m := res.Message
	h := headerDoc{
		From: m.From, Sender: m.Sender, ReplyTo: m.ReplyTo, To: m.To, Cc: m.Cc, Subject: m.Subject, Date: m.Date,
		MessageID: m.MessageID, InReplyTo: m.InReplyTo, References: m.References, AutoSubmitted: m.AutoSubmitted,
		IsReply: m.IsReply, HasText: m.HasText, HasHTML: m.HasHTML, TextTruncated: m.TextTruncated, HTMLTruncated: m.HTMLTruncated,
	}
	atts := m.Attachments
	if atts == nil {
		atts = []domain.InboundAttachmentInfo{}
	}
	tag, err := clientpg.Conn(ctx, r.pool).Exec(ctx, `
		UPDATE inbound_messages SET state = 'available', failure_code = NULL, raw = $3, size_bytes = $4, headers = $5,
			text_body = $6, html_body = $7, attachments = $8, available_at = $9
		WHERE id = $1 AND state = 'pending' AND attempts = $2`,
		c.ID, c.Attempts, res.Raw, int64(len(res.Raw)), marshal(h), nullable(m.Text), nullable(m.HTML), marshal(atts), micro(now))
	if err != nil {
		return false, wrap("store inbound message", inbound.ErrUnavailable, err)
	}
	return tag.RowsAffected() == 1, nil
}

// Fail sets the state failed and deletes the raw bytes.
func (r *Inbound) Fail(ctx context.Context, c inbound.Claim, code string, _ time.Time) (bool, error) {
	tag, err := clientpg.Conn(ctx, r.pool).Exec(ctx, `
		UPDATE inbound_messages SET state = 'failed', failure_code = $3, raw = NULL
		WHERE id = $1 AND state = 'pending' AND attempts = $2`, c.ID, c.Attempts, code)
	if err != nil {
		return false, wrap("fail inbound message", inbound.ErrUnavailable, err)
	}
	return tag.RowsAffected() == 1, nil
}

// Defer moves the next attempt of a claimed row.
func (r *Inbound) Defer(ctx context.Context, c inbound.Claim, at time.Time) (bool, error) {
	tag, err := clientpg.Conn(ctx, r.pool).Exec(ctx, `
		UPDATE inbound_messages SET next_attempt_at = $3 WHERE id = $1 AND state = 'pending' AND attempts = $2`,
		c.ID, c.Attempts, micro(at))
	if err != nil {
		return false, wrap("defer inbound message", inbound.ErrUnavailable, err)
	}
	return tag.RowsAffected() == 1, nil
}

func validID(id string) bool {
	_, err := uuid.Parse(id)
	return err == nil
}

// Get returns a message with the state available.
func (r *Inbound) Get(ctx context.Context, id string) (inbound.Message, error) {
	if !validID(id) {
		return inbound.Message{}, inbound.ErrNotFound
	}
	var (
		m                                   inbound.Message
		uid                                 uuid.UUID
		recipients, verdicts, headers, atts []byte
		text, html                          *string
	)
	err := clientpg.Conn(ctx, r.pool).QueryRow(ctx, `
		SELECT id, received_at, size_bytes, recipients, verdicts, headers, text_body, html_body, attachments
		FROM inbound_messages WHERE id = $1 AND state = 'available'`, id).
		Scan(&uid, &m.ReceivedAt, &m.SizeBytes, &recipients, &verdicts, &headers, &text, &html, &atts)
	if err != nil {
		return inbound.Message{}, notFoundOr("get inbound message", inbound.ErrUnavailable, inbound.ErrNotFound, err)
	}
	m.ID, m.ReceivedAt = uid.String(), m.ReceivedAt.UTC()
	var rs []string
	var h headerDoc
	for _, d := range []struct {
		raw []byte
		to  any
	}{{recipients, &rs}, {verdicts, &m.Verdicts}, {headers, &h}, {atts, &m.Parsed.Attachments}} {
		if err := json.Unmarshal(d.raw, d.to); err != nil {
			return inbound.Message{}, fmt.Errorf("read the inbound message: %w", err)
		}
	}
	m.Recipients = toAddresses(rs)
	p := &m.Parsed
	p.From, p.Sender, p.ReplyTo, p.To, p.Cc = h.From, h.Sender, h.ReplyTo, h.To, h.Cc
	p.Subject, p.Date, p.MessageID, p.InReplyTo, p.References = h.Subject, h.Date, h.MessageID, h.InReplyTo, h.References
	p.AutoSubmitted, p.IsReply, p.HasText, p.HasHTML = h.AutoSubmitted, h.IsReply, h.HasText, h.HasHTML
	p.TextTruncated, p.HTMLTruncated = h.TextTruncated, h.HTMLTruncated
	if text != nil {
		p.Text = *text
	}
	if html != nil {
		p.HTML = *html
	}
	return m, nil
}

// Raw returns the raw bytes of a message with the state available.
func (r *Inbound) Raw(ctx context.Context, id string) ([]byte, error) {
	if !validID(id) {
		return nil, inbound.ErrNotFound
	}
	var raw []byte
	err := clientpg.Conn(ctx, r.pool).QueryRow(ctx,
		`SELECT raw FROM inbound_messages WHERE id = $1 AND state = 'available'`, id).Scan(&raw)
	if err != nil {
		return nil, notFoundOr("read inbound message", inbound.ErrUnavailable, inbound.ErrNotFound, err)
	}
	return raw, nil
}

// List returns a page of available messages.
func (r *Inbound) List(ctx context.Context, f inbound.Filter, after *inbound.Cursor, limit int) ([]inbound.Summary, error) {
	q := `SELECT id, received_at, size_bytes, jsonb_array_length(recipients), jsonb_array_length(attachments),
		COALESCE((headers->>'isReply')::boolean, false), COALESCE((headers->>'autoSubmitted')::boolean, false), verdicts
		FROM inbound_messages WHERE state = 'available'`
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	if f.From != nil {
		q += " AND received_at >= " + arg(micro(*f.From))
	}
	if f.To != nil {
		q += " AND received_at < " + arg(micro(*f.To))
	}
	if after != nil {
		q += " AND (received_at, id) < (" + arg(micro(after.ReceivedAt)) + ", " + arg(after.ID) + "::uuid)"
	}
	q += " ORDER BY received_at DESC, id DESC LIMIT " + arg(limit)
	rows, err := clientpg.Conn(ctx, r.pool).Query(ctx, q, args...)
	if err != nil {
		return nil, wrap("list inbound messages", inbound.ErrUnavailable, err)
	}
	defer rows.Close()
	var out []inbound.Summary
	for rows.Next() {
		var (
			s        inbound.Summary
			id       uuid.UUID
			verdicts []byte
		)
		if err := rows.Scan(&id, &s.ReceivedAt, &s.SizeBytes, &s.RecipientCount, &s.AttachmentCount, &s.IsReply, &s.AutoSubmitted, &verdicts); err != nil {
			return nil, wrap("scan inbound message", inbound.ErrUnavailable, err)
		}
		if err := json.Unmarshal(verdicts, &s.Verdicts); err != nil {
			return nil, fmt.Errorf("read the verdicts: %w", err)
		}
		s.ID, s.ReceivedAt = id.String(), s.ReceivedAt.UTC()
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list inbound messages", inbound.ErrUnavailable, err)
	}
	return out, nil
}
