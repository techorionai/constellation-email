// Package memory has in-memory adapters of the message store, the send queue, and
// the idempotency store. Unit tests use them. The integration tests use
// PostgreSQL and Valkey. They are not for production.
package memory

import (
	"bytes"
	"context"
	"sort"
	"sync"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/deliveries"
	"github.com/techorionai/constellation-email/internal/ports/idempotency"
	"github.com/techorionai/constellation-email/internal/ports/messages"
	"github.com/techorionai/constellation-email/internal/ports/sendqueue"
)

func clone(m domain.Message) domain.Message {
	m.Recipients = append([]domain.Recipient(nil), m.Recipients...)
	return m
}

// Messages is an in-memory message store. It does not lock rows. It records the
// events, the audit entries, and the suppressions of each result.
type Messages struct {
	mu       sync.Mutex
	byID     map[domain.MessageID]domain.Message
	busy     map[domain.MessageID]bool
	events   []domain.MessageEvent
	notes    []domain.AuditNote
	supp     []domain.Suppression
	failNext error
	failSkip int
}

var _ messages.Store = (*Messages)(nil)

// NewMessages makes an empty store.
func NewMessages() *Messages {
	return &Messages{byID: map[domain.MessageID]domain.Message{}, busy: map[domain.MessageID]bool{}}
}

// SetBusy makes LockForSend return ErrBusy for the message.
func (s *Messages) SetBusy(id domain.MessageID, v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.busy[id] = v
}

// FailWriteAfter makes the WriteResult call after skip more calls return err.
func (s *Messages) FailWriteAfter(skip int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failNext, s.failSkip = err, skip
}

// Events returns the events of all results.
func (s *Messages) Events() []domain.MessageEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.MessageEvent(nil), s.events...)
}

// Notes returns the audit entries of all results.
func (s *Messages) Notes() []domain.AuditNote {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.AuditNote(nil), s.notes...)
}

// Suppressions returns the suppressions of all results.
func (s *Messages) Suppressions() []domain.Suppression {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.Suppression(nil), s.supp...)
}

// Count returns the number of messages.
func (s *Messages) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byID)
}

// Insert adds a message.
func (s *Messages) Insert(_ context.Context, m domain.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID[m.ID] = clone(m)
	return nil
}

// LockForSend returns a copy of the message.
func (s *Messages) LockForSend(_ context.Context, id domain.MessageID) (domain.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.byID[id]
	switch {
	case !ok:
		return domain.Message{}, messages.ErrNotFound
	case s.busy[id]:
		return domain.Message{}, messages.ErrBusy
	}
	return clone(m), nil
}

// WriteResult stores the new message and records the rest of the outcome.
func (s *Messages) WriteResult(_ context.Context, o domain.SendOutcome) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failNext != nil {
		if s.failSkip > 0 {
			s.failSkip--
		} else {
			err := s.failNext
			s.failNext = nil
			return err
		}
	}
	cur, ok := s.byID[o.Message.ID]
	if !ok {
		return messages.ErrNotFound
	}
	// The same rule as the PostgreSQL store: write only to a message that is
	// open and has the attempt number of the outcome, or the number before it.
	if (cur.State != domain.StateQueued && cur.State != domain.StateSending) ||
		cur.Attempts < o.Message.Attempts-1 || cur.Attempts > o.Message.Attempts {
		return messages.ErrStale
	}
	s.byID[o.Message.ID] = clone(o.Message)
	s.events = append(s.events, o.Events...)
	s.notes = append(s.notes, o.Notes...)
	s.supp = append(s.supp, o.Suppressions...)
	return nil
}

// Get returns a copy of the message.
func (s *Messages) Get(_ context.Context, id domain.MessageID) (domain.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.byID[id]
	if !ok {
		return domain.Message{}, messages.ErrNotFound
	}
	return clone(m), nil
}

// List returns the messages, newest first.
func (s *Messages) List(_ context.Context, f messages.Filter, after *messages.Cursor, limit int) ([]domain.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []domain.Message
	for _, m := range s.byID {
		switch {
		case f.App != "" && m.SenderApp != f.App:
		case f.State != "" && m.State != f.State:
		case f.CreatedFrom != nil && m.CreatedAt.Before(*f.CreatedFrom):
		case f.CreatedTo != nil && !m.CreatedAt.Before(*f.CreatedTo):
		default:
			all = append(all, clone(m))
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].CreatedAt.Equal(all[j].CreatedAt) {
			return all[i].CreatedAt.After(all[j].CreatedAt)
		}
		return all[i].ID > all[j].ID
	})
	var out []domain.Message
	for _, m := range all {
		if after != nil && !m.CreatedAt.Before(after.CreatedAt) && (!m.CreatedAt.Equal(after.CreatedAt) || m.ID >= after.ID) {
			continue
		}
		out = append(out, m)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// Pending returns the messages in the state queued or sending.
func (s *Messages) Pending(_ context.Context, after domain.MessageID, limit int) ([]messages.Pending, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []messages.Pending
	for _, m := range s.byID {
		if (m.State == domain.StateQueued || m.State == domain.StateSending) && m.ID > after {
			out = append(out, messages.Pending{ID: m.ID, Due: m.NextAttemptAt})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// DeleteBefore deletes the messages with a send time before t.
func (s *Messages) DeleteBefore(_ context.Context, t time.Time, limit int) ([]domain.MessageID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.MessageID
	for id, m := range s.byID {
		open := m.State == domain.StateQueued || m.State == domain.StateSending
		if m.SendAt.Before(t) && !open && len(out) < limit {
			delete(s.byID, id)
			out = append(out, id)
		}
	}
	return out, nil
}

// Unavailable is always false.
func (s *Messages) Unavailable(error) bool { return false }

// Queue is an in-memory send queue.
type Queue struct {
	mu     sync.Mutex
	due    map[domain.MessageID]time.Time
	acked  []domain.MessageID
	failEn error
}

var _ sendqueue.Queue = (*Queue)(nil)

// NewQueue makes an empty queue.
func NewQueue() *Queue { return &Queue{due: map[domain.MessageID]time.Time{}} }

// FailEnqueue makes Enqueue return err, until FailEnqueue(nil).
func (q *Queue) FailEnqueue(err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.failEn = err
}

// Due returns the due time of a message and whether it is in the queue.
func (q *Queue) Due(id domain.MessageID) (time.Time, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t, ok := q.due[id]
	return t, ok
}

// Acked returns the IDs that Ack removed, in order.
func (q *Queue) Acked() []domain.MessageID {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]domain.MessageID(nil), q.acked...)
}

// Enqueue adds the ID if it is not in the queue.
func (q *Queue) Enqueue(_ context.Context, id domain.MessageID, due time.Time) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.failEn != nil {
		return q.failEn
	}
	if _, ok := q.due[id]; !ok {
		q.due[id] = due
	}
	return nil
}

// Lease gives the lease of the due IDs.
func (q *Queue) Lease(_ context.Context, now time.Time, max int, lease time.Duration) ([]domain.MessageID, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var ids []domain.MessageID
	for id, due := range q.due {
		if !due.After(now) {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if len(ids) > max {
		ids = ids[:max]
	}
	for _, id := range ids {
		q.due[id] = now.Add(lease)
	}
	return ids, nil
}

// Ack removes the ID.
func (q *Queue) Ack(_ context.Context, id domain.MessageID) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.due, id)
	q.acked = append(q.acked, id)
	return nil
}

// Retry sets the due time of an ID in the queue.
func (q *Queue) Retry(_ context.Context, id domain.MessageID, due time.Time) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.due[id]; ok {
		q.due[id] = due
	}
	return nil
}

// Depth returns the number of IDs.
func (q *Queue) Depth(context.Context) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.due), nil
}

// Idempotency is an in-memory store of idempotency keys.
type Idempotency struct {
	mu         sync.Mutex
	keys       map[idempotency.Key]entry
	inProgress map[idempotency.Key]bool
}

type entry struct {
	hash []byte
	id   domain.MessageID
}

var _ idempotency.Store = (*Idempotency)(nil)

// NewIdempotency makes an empty store.
func NewIdempotency() *Idempotency {
	return &Idempotency{keys: map[idempotency.Key]entry{}, inProgress: map[idempotency.Key]bool{}}
}

// SetInProgress makes Insert return InProgress for the key.
func (s *Idempotency) SetInProgress(k idempotency.Key) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inProgress[k] = true
}

// Lookup reads the key.
func (s *Idempotency) Lookup(_ context.Context, k idempotency.Key, hash []byte) (idempotency.Result, domain.MessageID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.keys[k]
	switch {
	case !ok:
		return idempotency.NotFound, "", nil
	case bytes.Equal(e.hash, hash):
		return idempotency.SameRequest, e.id, nil
	}
	return idempotency.OtherRequest, e.id, nil
}

// Insert adds the key.
func (s *Idempotency) Insert(_ context.Context, k idempotency.Key, hash []byte, id domain.MessageID) (idempotency.Result, domain.MessageID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inProgress[k] {
		return idempotency.InProgress, "", nil
	}
	if e, ok := s.keys[k]; ok {
		if bytes.Equal(e.hash, hash) {
			return idempotency.SameRequest, e.id, nil
		}
		return idempotency.OtherRequest, e.id, nil
	}
	s.keys[k] = entry{hash: hash, id: id}
	return idempotency.Inserted, id, nil
}

// Unavailable is always false.
func (s *Idempotency) Unavailable(error) bool { return false }

// Deliveries is an in-memory store of the delivery notifications. It keeps the
// messages of a Messages store and reads their recipients.
type Deliveries struct {
	mu       sync.Mutex
	msgs     *Messages
	seen     map[string]bool
	supp     map[string]domain.Suppression
	failNext error
}

var _ deliveries.Store = (*Deliveries)(nil)

// NewDeliveries makes a store that works on the messages of msgs.
func NewDeliveries(msgs *Messages) *Deliveries {
	return &Deliveries{msgs: msgs, seen: map[string]bool{}, supp: map[string]domain.Suppression{}}
}

// FailNext makes the next Record call return err.
func (d *Deliveries) FailNext(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failNext = err
}

// SeedSuppression adds a suppression for an address.
func (d *Deliveries) SeedSuppression(address string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.supp[domain.AddressKey(address)] = domain.Suppression{ID: "seed", Address: address, Reason: domain.ReasonManual}
}

// Suppressions returns the suppressions that the store has.
func (d *Deliveries) Suppressions() []domain.Suppression {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]domain.Suppression, 0, len(d.supp))
	for _, s := range d.supp {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Address < out[j].Address })
	return out
}

// Record keeps the ID.
func (d *Deliveries) Record(_ context.Context, provider, id string, _ time.Time) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failNext != nil {
		err := d.failNext
		d.failNext = nil
		return false, err
	}
	k := provider + "\x00" + id
	if d.seen[k] {
		return false, nil
	}
	d.seen[k] = true
	return true, nil
}

// LockMessage returns a copy of the message with the reference.
func (d *Deliveries) LockMessage(_ context.Context, ref domain.ProviderRef) (domain.Message, error) {
	d.msgs.mu.Lock()
	defer d.msgs.mu.Unlock()
	for _, m := range d.msgs.byID {
		if m.Ref == ref {
			return clone(m), nil
		}
	}
	return domain.Message{}, deliveries.ErrNotFound
}

// WriteRecipients stores the recipients of the message.
func (d *Deliveries) WriteRecipients(_ context.Context, m domain.Message) error {
	d.msgs.mu.Lock()
	defer d.msgs.mu.Unlock()
	cur, ok := d.msgs.byID[m.ID]
	if !ok {
		return deliveries.ErrNotFound
	}
	cur.Recipients = append([]domain.Recipient(nil), m.Recipients...)
	cur.UpdatedAt = m.UpdatedAt
	d.msgs.byID[m.ID] = cur
	return nil
}

// AddSuppression adds the suppression if the address has none.
func (d *Deliveries) AddSuppression(_ context.Context, s domain.Suppression) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	k := domain.AddressKey(s.Address)
	if _, ok := d.supp[k]; ok {
		return false, nil
	}
	d.supp[k] = s
	return true, nil
}

// Unavailable is always false.
func (d *Deliveries) Unavailable(error) bool { return false }
