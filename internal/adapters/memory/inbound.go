package memory

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inbound"
)

type inboundRow struct {
	id, provider, providerMessageID string
	state                           domain.InboundState
	failureCode                     string
	attempts                        int
	nextAttempt, receivedAt         time.Time
	ref                             *domain.ContentRef
	raw                             []byte
	size                            int64
	recipients                      []domain.Address
	verdicts                        domain.Verdicts
	parsed                          domain.InboundMessage
}

// InboundRow is a copy of the data of a row for tests.
type InboundRow struct {
	State       domain.InboundState
	FailureCode string
	Attempts    int
	NextAttempt time.Time
	HasRaw      bool
}

// Inbound is an in-memory store of the inbound messages. Unit tests use it.
type Inbound struct {
	mu       sync.Mutex
	rows     map[string]*inboundRow
	byKey    map[string]string
	failNext error
}

var _ inbound.Store = (*Inbound)(nil)

// NewInbound makes an empty store.
func NewInbound() *Inbound {
	return &Inbound{rows: map[string]*inboundRow{}, byKey: map[string]string{}}
}

// FailNext makes the next call of Store return err.
func (s *Inbound) FailNext(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failNext = err
}

// Row returns a copy of the data of a row.
func (s *Inbound) Row(id string) (InboundRow, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[id]
	if !ok {
		return InboundRow{}, false
	}
	return InboundRow{State: r.state, FailureCode: r.failureCode, Attempts: r.attempts, NextAttempt: r.nextAttempt, HasRaw: r.raw != nil}, true
}

// IDs returns the IDs of all rows.
func (s *Inbound) IDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.rows))
	for id := range s.rows {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Insert stores a pending row.
func (s *Inbound) Insert(_ context.Context, n inbound.New) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := n.Receipt.ProviderRef.Provider + "\x00" + n.Receipt.ProviderRef.ID
	if _, ok := s.byKey[key]; ok {
		return false, nil
	}
	r := &inboundRow{
		id: n.ID, provider: n.Receipt.ProviderRef.Provider, providerMessageID: n.Receipt.ProviderRef.ID, state: domain.InboundPending,
		nextAttempt: n.Now.UTC(), receivedAt: n.Receipt.ReceivedAt.UTC(),
		recipients: append([]domain.Address(nil), n.Receipt.Recipients...), verdicts: n.Receipt.Verdicts,
	}
	if ref := n.Receipt.Content.Ref; ref != nil {
		c := *ref
		r.ref = &c
	} else {
		r.raw = append([]byte(nil), n.Receipt.Content.Raw...)
		r.size = int64(len(r.raw))
	}
	s.rows[n.ID] = r
	s.byKey[key] = n.ID
	return true, nil
}

// Claim takes one due pending row.
func (s *Inbound) Claim(_ context.Context, now time.Time, lease time.Duration, maxAttempts int) (inbound.Claim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var pick *inboundRow
	for _, r := range s.rows {
		if r.state != domain.InboundPending || r.nextAttempt.After(now) {
			continue
		}
		if maxAttempts > 0 && r.attempts >= maxAttempts {
			r.state, r.failureCode, r.raw = domain.InboundFailed, domain.InboundFetchFailed, nil
			continue
		}
		if pick == nil || r.nextAttempt.Before(pick.nextAttempt) || (r.nextAttempt.Equal(pick.nextAttempt) && r.id < pick.id) {
			pick = r
		}
	}
	if pick == nil {
		return inbound.Claim{}, inbound.ErrNoWork
	}
	pick.attempts++
	pick.nextAttempt = now.Add(lease).UTC()
	c := inbound.Claim{
		ID: pick.id, Provider: pick.provider, ProviderMessageID: pick.providerMessageID, Attempts: pick.attempts,
		ReceivedAt: pick.receivedAt, Verdicts: pick.verdicts, Recipients: append([]domain.Address(nil), pick.recipients...),
	}
	if pick.ref != nil {
		ref := *pick.ref
		c.Ref = &ref
	} else {
		c.Raw = append([]byte(nil), pick.raw...)
	}
	return c, nil
}

func (s *Inbound) claimed(c inbound.Claim) *inboundRow {
	r := s.rows[c.ID]
	if r == nil || r.state != domain.InboundPending || r.attempts != c.Attempts {
		return nil
	}
	return r
}

// Store writes the parsed form.
func (s *Inbound) Store(_ context.Context, c inbound.Claim, res inbound.Result, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failNext; err != nil {
		s.failNext = nil
		return false, err
	}
	r := s.claimed(c)
	if r == nil {
		return false, nil
	}
	r.state, r.failureCode = domain.InboundAvailable, ""
	r.raw, r.size, r.parsed = append([]byte(nil), res.Raw...), int64(len(res.Raw)), res.Message
	return true, nil
}

// Fail sets the state failed.
func (s *Inbound) Fail(_ context.Context, c inbound.Claim, code string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.claimed(c)
	if r == nil {
		return false, nil
	}
	r.state, r.failureCode, r.raw = domain.InboundFailed, code, nil
	return true, nil
}

// Defer moves the next attempt.
func (s *Inbound) Defer(_ context.Context, c inbound.Claim, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.claimed(c)
	if r == nil {
		return false, nil
	}
	r.nextAttempt = at.UTC()
	return true, nil
}

func (s *Inbound) available(id string) *inboundRow {
	r := s.rows[id]
	if r == nil || r.state != domain.InboundAvailable {
		return nil
	}
	return r
}

// Get returns an available message.
func (s *Inbound) Get(_ context.Context, id string) (inbound.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.available(id)
	if r == nil {
		return inbound.Message{}, inbound.ErrNotFound
	}
	return inbound.Message{
		ID: r.id, ReceivedAt: r.receivedAt, SizeBytes: r.size, Recipients: append([]domain.Address(nil), r.recipients...),
		Verdicts: r.verdicts, Parsed: r.parsed,
	}, nil
}

// Raw returns the raw bytes of an available message.
func (s *Inbound) Raw(_ context.Context, id string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.available(id)
	if r == nil {
		return nil, inbound.ErrNotFound
	}
	return append([]byte(nil), r.raw...), nil
}

// List returns a page of available messages.
func (s *Inbound) List(_ context.Context, f inbound.Filter, after *inbound.Cursor, limit int) ([]inbound.Summary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows []*inboundRow
	for _, r := range s.rows {
		if r.state != domain.InboundAvailable {
			continue
		}
		if f.From != nil && r.receivedAt.Before(*f.From) {
			continue
		}
		if f.To != nil && !r.receivedAt.Before(*f.To) {
			continue
		}
		if after != nil && !r.receivedAt.Before(after.ReceivedAt) && (!r.receivedAt.Equal(after.ReceivedAt) || r.id >= after.ID) {
			continue
		}
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].receivedAt.Equal(rows[j].receivedAt) {
			return rows[i].receivedAt.After(rows[j].receivedAt)
		}
		return rows[i].id > rows[j].id
	})
	if len(rows) > limit {
		rows = rows[:limit]
	}
	out := make([]inbound.Summary, 0, len(rows))
	for _, r := range rows {
		out = append(out, inbound.Summary{
			ID: r.id, ReceivedAt: r.receivedAt, SizeBytes: r.size, RecipientCount: len(r.recipients),
			AttachmentCount: len(r.parsed.Attachments), IsReply: r.parsed.IsReply, AutoSubmitted: r.parsed.AutoSubmitted, Verdicts: r.verdicts,
		})
	}
	return out, nil
}

// Unavailable always returns false.
func (s *Inbound) Unavailable(error) bool { return false }
