// Package inboundtest is the contract test suite of the store port
// inbound.Store. Each adapter calls Run in its tests with a Harness. The cases
// are S1 to S8 of the plan and S9 (the limit of the attempts).
package inboundtest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inbound"
)

// Row is the data of a row that the suite checks. The adapter reads it from its
// storage, outside the port.
type Row struct {
	State       domain.InboundState
	FailureCode string
	Attempts    int
	NextAttempt time.Time
	// HasRaw tells whether the row keeps raw bytes.
	HasRaw bool
}

// Harness connects the suite to an adapter.
type Harness struct {
	// New returns an empty store. Each call returns a store with no row.
	New func(t *testing.T) inbound.Store
	// Row reads a row of the store. ok is false if the store has no row.
	Row func(t *testing.T, s inbound.Store, id string) (row Row, ok bool)
}

var seq atomic.Int64

func newID() string { return fmt.Sprintf("00000000-0000-7000-8000-%012d", seq.Add(1)) }

// maxTries is the limit of the attempts that the suite gives to Claim.
const maxTries = 10

const rawText = "Subject: x\r\n\r\nbody"

func newReceipt(msgID string, at time.Time) domain.InboundReceipt {
	return domain.InboundReceipt{
		NotificationID: "n-" + msgID, ProviderRef: domain.ProviderRef{Provider: "test", ID: msgID}, ReceivedAt: at,
		Recipients: []domain.Address{"a@example.test"},
		Verdicts: domain.Verdicts{
			Spam: domain.VerdictPass, Virus: domain.VerdictPass, SPF: domain.VerdictPass,
			DKIM: domain.VerdictPass, DMARC: domain.VerdictPass,
		},
		Content: domain.InboundContent{Raw: []byte(rawText)},
	}
}

func insert(t *testing.T, s inbound.Store, msgID string, at time.Time) string {
	t.Helper()
	id := newID()
	ok, err := s.Insert(context.Background(), inbound.New{ID: id, Receipt: newReceipt(msgID, at), Now: at})
	if err != nil || !ok {
		t.Fatalf("insert: ok = %v, error = %v", ok, err)
	}
	return id
}

func result() inbound.Result {
	return inbound.Result{Raw: []byte(rawText), Message: domain.InboundMessage{
		From: []domain.InboundMailbox{{Address: "x@example.test"}}, Subject: "x", Text: "body", HasText: true,
	}}
}

func claim(t *testing.T, s inbound.Store, now time.Time, lease time.Duration) inbound.Claim {
	t.Helper()
	c, err := s.Claim(context.Background(), now, lease, maxTries)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	return c
}

func makeAvailable(t *testing.T, s inbound.Store, msgID string, at time.Time) string {
	t.Helper()
	id := insert(t, s, msgID, at)
	c := claim(t, s, at, time.Minute)
	if ok, err := s.Store(context.Background(), c, result(), at); err != nil || !ok {
		t.Fatalf("store: ok = %v, error = %v", ok, err)
	}
	return id
}

// Run runs the cases S1 to S9.
func Run(t *testing.T, h Harness) {
	t.Helper()
	ctx := context.Background()
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	// S1: duplicate_insert
	t.Run("duplicate_insert", func(t *testing.T) {
		s := h.New(t)
		insert(t, s, "dup-1", t0)
		ok, err := s.Insert(ctx, inbound.New{ID: newID(), Receipt: newReceipt("dup-1", t0), Now: t0})
		if err != nil || ok {
			t.Fatalf("second insert: ok = %v, error = %v, want false and no error", ok, err)
		}
		claim(t, s, t0, time.Minute)
		if _, err := s.Claim(ctx, t0, time.Minute, maxTries); !errors.Is(err, inbound.ErrNoWork) {
			t.Fatalf("second claim: %v, want ErrNoWork (one row)", err)
		}
	})

	// S2: claim_from_two_callers
	t.Run("claim_from_two_callers", func(t *testing.T) {
		s := h.New(t)
		id := insert(t, s, "claim-1", t0)
		var wg sync.WaitGroup
		got := make(chan inbound.Claim, 2)
		errs := make(chan error, 2)
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, err := s.Claim(ctx, t0, time.Minute, maxTries)
				if err != nil {
					errs <- err
					return
				}
				got <- c
			}()
		}
		wg.Wait()
		close(got)
		close(errs)
		if len(got) != 1 || len(errs) != 1 {
			t.Fatalf("claims = %d, errors = %d, want 1 and 1", len(got), len(errs))
		}
		if err := <-errs; !errors.Is(err, inbound.ErrNoWork) {
			t.Fatalf("the other caller got %v, want ErrNoWork", err)
		}
		c := <-got
		if c.ID != id || c.Attempts != 1 {
			t.Fatalf("claim = %+v", c)
		}
		row, ok := h.Row(t, s, id)
		if !ok || row.Attempts != 1 || !row.NextAttempt.Equal(t0.Add(time.Minute)) || row.State != domain.InboundPending {
			t.Fatalf("row = %+v, ok = %v", row, ok)
		}
	})

	// S3: claim_not_due
	t.Run("claim_not_due", func(t *testing.T) {
		s := h.New(t)
		insert(t, s, "future-1", t0.Add(time.Hour))
		if _, err := s.Claim(ctx, t0, time.Minute, maxTries); !errors.Is(err, inbound.ErrNoWork) {
			t.Fatalf("claim: %v, want ErrNoWork", err)
		}
	})

	// S4: store_with_fencing_token
	t.Run("store_with_fencing_token", func(t *testing.T) {
		s := h.New(t)
		id := insert(t, s, "fence-1", t0)
		old := claim(t, s, t0, time.Minute)
		late := claim(t, s, t0.Add(2*time.Minute), time.Minute)
		if late.Attempts != 2 {
			t.Fatalf("attempts = %d, want 2", late.Attempts)
		}
		if ok, err := s.Store(ctx, old, result(), t0); err != nil || ok {
			t.Fatalf("store with the old attempts: ok = %v, error = %v, want false", ok, err)
		}
		if row, _ := h.Row(t, s, id); row.State != domain.InboundPending {
			t.Fatalf("state = %q after the refused store", row.State)
		}
		if ok, err := s.Store(ctx, late, result(), t0.Add(2*time.Minute)); err != nil || !ok {
			t.Fatalf("store with the new attempts: ok = %v, error = %v", ok, err)
		}
		if row, _ := h.Row(t, s, id); row.State != domain.InboundAvailable {
			t.Fatalf("state = %q, want available", row.State)
		}
		if ok, err := s.Store(ctx, late, result(), t0); err != nil || ok {
			t.Fatalf("second store: ok = %v, error = %v, want false (the state is not pending)", ok, err)
		}
	})

	// S5: fail_with_each_code
	t.Run("fail_with_each_code", func(t *testing.T) {
		for _, code := range []string{
			domain.InboundFetchFailed, domain.InboundContentNotFound, domain.InboundTooLarge,
			domain.InboundContentRefused, domain.InboundUnreadable, domain.InboundVirusDetected,
		} {
			s := h.New(t)
			id := insert(t, s, "fail-"+code, t0)
			c := claim(t, s, t0, time.Minute)
			if ok, err := s.Fail(ctx, c, code, t0); err != nil || !ok {
				t.Fatalf("%s: fail: ok = %v, error = %v", code, ok, err)
			}
			row, _ := h.Row(t, s, id)
			if row.State != domain.InboundFailed || row.FailureCode != code {
				t.Errorf("%s: row = %+v", code, row)
			}
			if code == domain.InboundVirusDetected && row.HasRaw {
				t.Errorf("%s: the row keeps the raw bytes", code)
			}
		}
	})

	// S6: list_shows_available_only
	t.Run("list_shows_available_only", func(t *testing.T) {
		s := h.New(t)
		insert(t, s, "l-pending", t0)
		insert(t, s, "l-failed", t0)
		// The first claim takes one of the 2 rows and fails it. The second claim
		// takes the other row, and it stays pending.
		c1 := claim(t, s, t0, time.Minute)
		claim(t, s, t0, time.Minute)
		if _, err := s.Fail(ctx, c1, domain.InboundUnreadable, t0); err != nil {
			t.Fatal(err)
		}
		avail := makeAvailable(t, s, "l-available", t0.Add(2*time.Second))
		items, err := s.List(ctx, inbound.Filter{}, nil, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 1 || items[0].ID != avail {
			t.Fatalf("items = %+v, want only %s", items, avail)
		}
	})

	// S7: list_order_and_pages
	t.Run("list_order_and_pages", func(t *testing.T) {
		s := h.New(t)
		times := []time.Time{t0, t0.Add(time.Second), t0.Add(time.Second), t0.Add(2 * time.Second), t0.Add(3 * time.Second)}
		for i, at := range times {
			makeAvailable(t, s, fmt.Sprintf("p-%d", i), at)
		}
		var seen []string
		var cursor *inbound.Cursor
		for range 10 {
			items, err := s.List(ctx, inbound.Filter{}, cursor, 2)
			if err != nil {
				t.Fatal(err)
			}
			if len(items) == 0 {
				break
			}
			for _, it := range items {
				seen = append(seen, it.ID)
			}
			last := items[len(items)-1]
			cursor = &inbound.Cursor{ReceivedAt: last.ReceivedAt, ID: last.ID}
		}
		uniq := map[string]bool{}
		for _, id := range seen {
			uniq[id] = true
		}
		if len(seen) != 5 || len(uniq) != 5 {
			t.Fatalf("pages gave %d items with %d different IDs, want 5: %v", len(seen), len(uniq), seen)
		}
		items, err := s.List(ctx, inbound.Filter{}, nil, 10)
		if err != nil {
			t.Fatal(err)
		}
		for i := 1; i < len(items); i++ {
			a, b := items[i-1], items[i]
			if a.ReceivedAt.Before(b.ReceivedAt) || (a.ReceivedAt.Equal(b.ReceivedAt) && a.ID < b.ID) {
				t.Fatalf("order is not received descending then ID descending: %+v then %+v", a, b)
			}
		}
		from, to := t0.Add(time.Second), t0.Add(3*time.Second)
		filtered, err := s.List(ctx, inbound.Filter{From: &from, To: &to}, nil, 10)
		if err != nil || len(filtered) != 3 {
			t.Fatalf("filter: %d items, error = %v, want 3 (from included, to excluded)", len(filtered), err)
		}
	})

	// S8: get_not_visible
	t.Run("get_not_visible", func(t *testing.T) {
		s := h.New(t)
		insert(t, s, "g-pending", t0)
		insert(t, s, "g-failed", t0)
		pending := claim(t, s, t0, time.Minute)
		failed := claim(t, s, t0, time.Minute)
		if _, err := s.Fail(ctx, failed, domain.InboundUnreadable, t0); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{pending.ID, failed.ID, "00000000-0000-7000-8000-ffffffffffff"} {
			if _, err := s.Get(ctx, id); !errors.Is(err, inbound.ErrNotFound) {
				t.Errorf("get %s: %v, want ErrNotFound", id, err)
			}
			if _, err := s.Raw(ctx, id); !errors.Is(err, inbound.ErrNotFound) {
				t.Errorf("raw %s: %v, want ErrNotFound", id, err)
			}
		}
		okID := makeAvailable(t, s, "g-ok", t0)
		m, err := s.Get(ctx, okID)
		if err != nil || m.ID != okID || m.Parsed.Subject != "x" || m.Parsed.Text != "body" {
			t.Fatalf("get: %+v, %v", m, err)
		}
		raw, err := s.Raw(ctx, okID)
		if err != nil || string(raw) != rawText {
			t.Fatalf("raw: %q, %v", raw, err)
		}
	})

	// S9: claim_stops_at_the_attempt_limit
	t.Run("claim_stops_at_the_attempt_limit", func(t *testing.T) {
		s := h.New(t)
		id := insert(t, s, "limit-1", t0)
		// Each claim ends with no result, like a process that stops. The lease
		// ends and the row is due again.
		at := t0
		for i := 1; i <= 3; i++ {
			c, err := s.Claim(ctx, at, time.Minute, 3)
			if err != nil || c.Attempts != i {
				t.Fatalf("claim %d: attempts = %d, error = %v", i, c.Attempts, err)
			}
			at = at.Add(2 * time.Minute)
		}
		if _, err := s.Claim(ctx, at, time.Minute, 3); !errors.Is(err, inbound.ErrNoWork) {
			t.Fatalf("claim after the limit: %v, want ErrNoWork", err)
		}
		row, ok := h.Row(t, s, id)
		if !ok || row.State != domain.InboundFailed || row.FailureCode != domain.InboundFetchFailed || row.HasRaw || row.Attempts != 3 {
			t.Fatalf("row = %+v, ok = %v, want failed with fetch_failed, 3 attempts, and no raw bytes", row, ok)
		}
		// The failed row does not stop the claim of the next row.
		insert(t, s, "limit-2", at)
		next, err := s.Claim(ctx, at, time.Minute, 3)
		if err != nil || next.ID == id {
			t.Fatalf("claim of the next row: %+v, %v", next, err)
		}
	})
}
