package worker_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/messages"
)

// R13: the worker checks the sender rules again at send time. A message of an app
// whose rule an admin deleted fails with permanent_rejection and no send.
func TestR13_SenderRuleCheckedAtSendTime(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	id := f.add(t, "r13", "a@example.test")
	f.rules = nil
	f.w.Process(ctx, id)
	m := f.get(t, id)
	if m.State != domain.StateFailed || m.FailureCode != domain.FailureCodePermanentRejection || f.sender.Calls() != 0 {
		t.Fatalf("message = %+v, calls = %d", m, f.sender.Calls())
	}
	if got := f.queue.Acked(); len(got) != 1 || got[0] != id {
		t.Fatalf("acked = %v, want the message removed from the queue", got)
	}
	if len(f.store.Events()) != 1 || f.store.Events()[0].Type != domain.EventMessageFailed {
		t.Fatalf("events = %+v", f.store.Events())
	}

	// With the rule in place the message goes out.
	f = newFixture(t)
	id = f.add(t, "r13b", "a@example.test")
	f.w.Process(ctx, id)
	if m := f.get(t, id); m.State != domain.StateSent || f.sender.Calls() != 1 {
		t.Fatalf("message = %+v", m)
	}
}

// R16: a late result of an attempt whose lease ended does not overwrite the state
// of a message that another attempt changed.
func TestR16_LateResultIsNotWritten(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	id := f.add(t, "r16", "a@example.test")
	// Attempt 1 claims the message and starts a long send.
	a1 := f.get(t, id).Begin(now)
	if err := f.store.WriteResult(ctx, domain.SendOutcome{Message: a1}); err != nil {
		t.Fatalf("claim of attempt 1: %v", err)
	}
	// The lease of attempt 1 ends. Attempt 2 claims the message.
	a2 := f.get(t, id).Begin(now)
	if err := f.store.WriteResult(ctx, domain.SendOutcome{Message: a2}); err != nil {
		t.Fatalf("claim of attempt 2: %v", err)
	}
	// The late result of attempt 1 has the attempt number 1.
	late1 := a1
	late1.State = domain.StateSent
	if err := f.store.WriteResult(ctx, domain.SendOutcome{Message: late1}); !errors.Is(err, messages.ErrStale) {
		t.Fatalf("the late result of attempt 1: error = %v, want ErrStale", err)
	}
	if got := f.get(t, id); got.State != domain.StateSending || got.Attempts != 2 {
		t.Fatalf("message = %+v", got)
	}
	b := a2
	// A final message takes no result.
	b.State = domain.StateSent
	if err := f.store.WriteResult(ctx, domain.SendOutcome{Message: b}); err != nil {
		t.Fatal(err)
	}
	late := b
	late.State = domain.StateFailed
	if err := f.store.WriteResult(ctx, domain.SendOutcome{Message: late}); !errors.Is(err, messages.ErrStale) {
		t.Fatalf("a result changed a final message: error = %v", err)
	}
}

// R8: the purge does not delete a message that waits for a send.
func TestR8_PurgeKeepsOpenMessages(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	queued := f.add(t, "r8-queued", "a@example.test")
	done := f.add(t, "r8-done", "a@example.test")
	f.w.Process(ctx, done)
	if f.get(t, done).State != domain.StateSent {
		t.Fatal("test data: the message is not sent")
	}
	ids, err := f.store.DeleteBefore(ctx, now.Add(time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != done {
		t.Fatalf("deleted = %v, want only %s", ids, done)
	}
	if _, err := f.store.Get(ctx, queued); err != nil {
		t.Fatalf("the queued message is gone: %v", err)
	}
}
