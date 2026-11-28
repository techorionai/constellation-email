package worker_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	platformmock "github.com/techorionai/constellation-platform-go/resources/test/mock"

	"github.com/techorionai/constellation-email/internal/adapters/memory"
	"github.com/techorionai/constellation-email/internal/adapters/memorysender"
	"github.com/techorionai/constellation-email/internal/app/worker"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/messages"
	"github.com/techorionai/constellation-email/internal/ports/senderrules"
	"github.com/techorionai/constellation-email/internal/ports/suppressions"
)

var now = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

// supRepo is a suppression store with a fixed list of addresses.
type supRepo struct{ addresses map[string]bool }

func (r supRepo) Insert(context.Context, domain.Suppression) error { return nil }
func (r supRepo) Delete(context.Context, string) (domain.Suppression, error) {
	return domain.Suppression{}, suppressions.ErrNotFound
}

func (r supRepo) FindByAddress(_ context.Context, a string) (domain.Suppression, error) {
	if r.addresses[a] {
		return domain.Suppression{ID: "s", Address: a}, nil
	}
	return domain.Suppression{}, suppressions.ErrNotFound
}

func (r supRepo) List(context.Context, suppressions.Filter, *suppressions.Cursor, int) ([]domain.Suppression, error) {
	return nil, nil
}
func (r supRepo) Unavailable(error) bool { return false }

// ruleRepo is a sender rule store with a list that a test can change.
type ruleRepo struct{ rules *[]domain.SenderRule }

func (r ruleRepo) Insert(context.Context, domain.SenderRule) error { return nil }
func (r ruleRepo) Delete(context.Context, string) (domain.SenderRule, error) {
	return domain.SenderRule{}, senderrules.ErrNotFound
}

func (r ruleRepo) List(_ context.Context, f senderrules.Filter, _ *senderrules.Cursor, _ int) ([]domain.SenderRule, error) {
	var out []domain.SenderRule
	for _, rule := range *r.rules {
		if f.App == "" || rule.App == f.App {
			out = append(out, rule)
		}
	}
	return out, nil
}
func (r ruleRepo) Unavailable(error) bool { return false }

type fixture struct {
	rules  []domain.SenderRule
	store  *memory.Messages
	queue  *memory.Queue
	sender *memorysender.Sender
	w      *worker.Worker
	clock  time.Time
}

func newFixture(t *testing.T, suppressed ...string) *fixture {
	t.Helper()
	f := &fixture{store: memory.NewMessages(), queue: memory.NewQueue(), sender: &memorysender.Sender{}, clock: now}
	f.rules = []domain.SenderRule{{ID: "r1", App: "helpdesk", Kind: domain.KindDomain, Value: "example.test"}}
	set := map[string]bool{}
	for _, a := range suppressed {
		set[domain.AddressKey(a)] = true
	}
	n := 0
	w, err := worker.New(worker.Deps{
		Messages: f.store, Suppressions: supRepo{set}, Rules: ruleRepo{&f.rules}, Queue: f.queue, Sender: f.sender, Tx: &platformmock.Transactor{},
		Provider: "memory", Policy: domain.RetryPolicy{Base: 30 * time.Second, Max: 30 * time.Minute, Attempts: 8, MaxAge: 12 * time.Hour},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return f.clock },
		NewID: func() string { n++; return "sup-" + strconv.Itoa(n) }, Rand: func() float64 { return 0.5 },
	})
	if err != nil {
		t.Fatal(err)
	}
	f.w = w
	return f
}

func (f *fixture) add(t *testing.T, id string, to ...string) domain.MessageID {
	t.Helper()
	m := domain.Message{
		ID: domain.MessageID(id), SenderApp: "helpdesk", State: domain.StateQueued, From: "noreply@example.test",
		Subject: "Hello", Text: "Body", SendAt: f.clock, NextAttemptAt: f.clock, CreatedAt: f.clock, UpdatedAt: f.clock,
	}
	for _, a := range to {
		m.Recipients = append(m.Recipients, domain.Recipient{Address: domain.Address(a), Kind: domain.KindTo, State: domain.RecipientPending})
	}
	if err := f.store.Insert(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if err := f.queue.Enqueue(context.Background(), m.ID, m.NextAttemptAt); err != nil {
		t.Fatal(err)
	}
	return m.ID
}

func (f *fixture) get(t *testing.T, id domain.MessageID) domain.Message {
	t.Helper()
	m, err := f.store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func recipients(m domain.Message) string {
	var s []string
	for _, r := range m.Recipients {
		s = append(s, string(r.State))
	}
	return strings.Join(s, ",")
}

// U13: the worker with the in-memory adapters.
func TestU13_Worker(t *testing.T) {
	ctx := context.Background()

	t.Run("success", func(t *testing.T) {
		f := newFixture(t)
		id := f.add(t, "m1", "a@example.test")
		f.w.Process(ctx, id)
		m := f.get(t, id)
		if m.State != domain.StateSent || m.Attempts != 1 || m.Ref.Provider != "memory" || m.MessageIDHeader == "" {
			t.Fatalf("message = %+v", m)
		}
		if got := f.queue.Acked(); len(got) != 1 || got[0] != id {
			t.Fatalf("acked = %v", got)
		}
		if ev := f.store.Events(); len(ev) != 1 || ev[0].Type != domain.EventMessageSent {
			t.Fatalf("events = %+v", ev)
		}
		if len(f.sender.Sent()) != 1 {
			t.Fatal("the provider did not get the message")
		}
	})

	t.Run("a transient error retries with the backoff", func(t *testing.T) {
		f := newFixture(t)
		id := f.add(t, "m2", "a@example.test")
		f.sender.FailWith(&domain.SendError{Kind: domain.FailureTransient, Reason: domain.ReasonConnectionFailed})
		f.w.Process(ctx, id)
		m := f.get(t, id)
		want := now.Add(15 * time.Second) // jitter 0.5 of 30 s
		if m.State != domain.StateQueued || m.Attempts != 1 || !m.NextAttemptAt.Equal(want) {
			t.Fatalf("message = %+v, want the retry at %s", m, want)
		}
		if due, ok := f.queue.Due(id); !ok || !due.Equal(want) {
			t.Fatalf("queue due = %s %v, want %s", due, ok, want)
		}
		if len(f.queue.Acked()) != 0 {
			t.Fatal("a retry must not ack the message")
		}
		// The next attempt succeeds.
		f.sender.FailWith(nil)
		f.clock = want
		f.w.Process(ctx, id)
		if m := f.get(t, id); m.State != domain.StateSent || m.Attempts != 2 {
			t.Fatalf("message = %+v", m)
		}
	})

	t.Run("a permanent error fails the message", func(t *testing.T) {
		f := newFixture(t)
		id := f.add(t, "m3", "a@example.test")
		f.sender.FailWith(&domain.SendError{Kind: domain.FailurePermanent, Reason: domain.ReasonMessageRejected})
		f.w.Process(ctx, id)
		m := f.get(t, id)
		if m.State != domain.StateFailed || m.FailureCode != domain.FailureCodePermanentRejection || len(f.queue.Acked()) != 1 {
			t.Fatalf("message = %+v", m)
		}
	})

	t.Run("a recipient suppressed after the enqueue gets no message", func(t *testing.T) {
		f := newFixture(t, "B@example.test")
		id := f.add(t, "m4", "a@example.test", "b@example.test")
		f.w.Process(ctx, id)
		m := f.get(t, id)
		sent := f.sender.Sent()
		if m.State != domain.StateSent || recipients(m) != "sent,suppressed" || len(sent) != 1 ||
			strings.Join(memorysender.Addresses(sent[0]), ",") != "a@example.test" {
			t.Fatalf("message = %+v, sent = %+v", m, sent)
		}
	})

	t.Run("all recipients suppressed after the enqueue", func(t *testing.T) {
		f := newFixture(t, "a@example.test", "b@example.test")
		id := f.add(t, "m5", "a@example.test", "b@example.test")
		f.w.Process(ctx, id)
		m := f.get(t, id)
		ev := f.store.Events()
		if m.State != domain.StateSuppressed || f.sender.Calls() != 0 || len(ev) != 1 || ev[0].Type != domain.EventMessageSuppressed ||
			len(f.queue.Acked()) != 1 {
			t.Fatalf("message = %+v, calls = %d, events = %+v", m, f.sender.Calls(), ev)
		}
	})

	t.Run("a mailbox rejection makes a suppression and an audit note", func(t *testing.T) {
		f := newFixture(t)
		id := f.add(t, "m6", "a@example.test", "gone@example.test")
		f.sender.Reject("gone@example.test", domain.RejectionMailboxGone)
		f.w.Process(ctx, id)
		m := f.get(t, id)
		if m.State != domain.StatePartiallySent || len(f.store.Suppressions()) != 1 || len(f.store.Notes()) != 1 {
			t.Fatalf("message = %+v, suppressions = %v, notes = %v", m, f.store.Suppressions(), f.store.Notes())
		}
	})

	t.Run("a message that is too old expires with no send", func(t *testing.T) {
		f := newFixture(t)
		id := f.add(t, "m7", "a@example.test")
		f.clock = now.Add(13 * time.Hour)
		f.w.Process(ctx, id)
		m := f.get(t, id)
		if m.State != domain.StateFailed || m.FailureCode != domain.FailureCodeExpired || f.sender.Calls() != 0 {
			t.Fatalf("message = %+v", m)
		}
	})

	t.Run("a message over the limit of the provider fails with no send", func(t *testing.T) {
		f := newFixture(t)
		f.sender.Caps.MaxMessageBytes = 100
		id := f.add(t, "m8", "a@example.test")
		f.w.Process(ctx, id)
		if m := f.get(t, id); m.State != domain.StateFailed || m.FailureCode != domain.FailureCodePermanentRejection || f.sender.Calls() != 0 {
			t.Fatalf("message = %+v", m)
		}
	})

	t.Run("a locked message and a deleted message", func(t *testing.T) {
		f := newFixture(t)
		id := f.add(t, "m9", "a@example.test")
		f.store.SetBusy(id, true)
		f.w.Process(ctx, id)
		if f.sender.Calls() != 0 || len(f.queue.Acked()) != 0 {
			t.Fatal("a locked message must stay in the queue")
		}
		f.w.Process(ctx, "gone")
		if got := f.queue.Acked(); len(got) != 1 || got[0] != "gone" {
			t.Fatalf("acked = %v", got)
		}
	})

	t.Run("a failed write of the result keeps the message in the queue", func(t *testing.T) {
		f := newFixture(t)
		id := f.add(t, "m10", "a@example.test")
		// The claim writes the state sending. The next write is the result.
		f.store.FailWriteAfter(1, errors.New("write failed"))
		f.w.Process(ctx, id)
		if m := f.get(t, id); m.State != domain.StateSending || len(f.queue.Acked()) != 0 || len(f.store.Events()) != 0 {
			t.Fatalf("message = %+v, acked = %v", m, f.queue.Acked())
		}
		// The lease ends and the message comes back. The next attempt sends it
		// again (decision D11).
		f.w.Process(ctx, id)
		if m := f.get(t, id); m.State != domain.StateSent || m.Attempts != 2 || len(f.sender.Sent()) != 2 {
			t.Fatalf("message = %+v", m)
		}
	})

	t.Run("a stopped worker leaves the message sending", func(t *testing.T) {
		f := newFixture(t)
		id := f.add(t, "m12", "a@example.test")
		f.sender.SetStalled(true)
		f.sender.Timeout = time.Minute
		cctx, cancel := context.WithCancel(ctx)
		go func() { time.Sleep(50 * time.Millisecond); cancel() }()
		f.w.Process(cctx, id)
		if m := f.get(t, id); m.State != domain.StateSending || len(f.queue.Acked()) != 0 {
			t.Fatalf("message = %+v", m)
		}
	})
}

func TestReconcile(t *testing.T) {
	f := newFixture(t)
	a := f.add(t, "a", "a@example.test")
	b := f.add(t, "b", "a@example.test")
	// A restart of Valkey with no data removes the IDs.
	_ = f.queue.Ack(context.Background(), a)
	_ = f.queue.Ack(context.Background(), b)
	if err := f.w.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []domain.MessageID{a, b} {
		if _, ok := f.queue.Due(id); !ok {
			t.Errorf("the reconcile job did not add %s", id)
		}
	}
	var _ messages.Store = f.store
}
