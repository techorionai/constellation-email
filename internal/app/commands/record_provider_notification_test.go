package commands_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	platformmock "github.com/techorionai/constellation-platform-go/resources/test/mock"

	memadapter "github.com/techorionai/constellation-email/internal/adapters/memory"
	"github.com/techorionai/constellation-email/internal/app/commands"
	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/deliveries"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
)

// fakeDecoder gives a fixed result.
type fakeDecoder struct {
	note providernotices.Notification
	err  error
}

func (f fakeDecoder) Decode(context.Context, providernotices.Raw) (providernotices.Notification, error) {
	return f.note, f.err
}

type notifyFixture struct {
	msgs   *memadapter.Messages
	store  *memadapter.Deliveries
	audit  *platformmock.AuditWriter
	events *platformmock.OutboxWriter
	gate   *commands.NotificationGate
	dec    *fakeDecoder
	h      *commands.RecordProviderNotificationHandler
}

const msgID domain.MessageID = "00000000-0000-4000-8000-0000000000aa"

func newNotifyFixture(t *testing.T) *notifyFixture {
	t.Helper()
	f := &notifyFixture{
		msgs: memadapter.NewMessages(), audit: &platformmock.AuditWriter{}, events: &platformmock.OutboxWriter{},
		gate: commands.NewNotificationGate(nil), dec: &fakeDecoder{},
	}
	f.store = memadapter.NewDeliveries(f.msgs)
	tx := &platformmock.Transactor{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := func() time.Time { return time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC) }
	refusals, err := commands.NewRefusals(commands.RefusalsDeps{
		Tx: tx, Writer: f.audit, Limiter: commands.NewRefusedLimiter(1000, nil), Log: log, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	base := commands.Base{
		Tx: tx, Audit: f.audit, Refusals: refusals, Log: log, Now: now, ClientID: "email",
		NewID: func() (string, error) { n++; return fmt.Sprintf("sup-%d", n), nil },
	}
	f.h, err = commands.NewRecordProviderNotification(commands.RecordProviderNotificationDeps{
		Base: base, Decoders: providernotices.Static{"ses": f.dec}, Store: f.store, Gate: f.gate, Events: f.events,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := domain.Message{
		ID: msgID, SenderApp: "app", State: domain.StateSent, Ref: domain.ProviderRef{Provider: "ses", ID: "prov-1"},
		Recipients: []domain.Recipient{
			{Address: "a@example.test", Kind: domain.KindTo, State: domain.RecipientSent},
			{Address: "b@example.test", Kind: domain.KindTo, State: domain.RecipientSent},
		},
	}
	if err := f.msgs.Insert(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	return f
}

func bounce(id, notification string, bounceType string, to ...domain.Address) domain.DeliveryEvent {
	return domain.DeliveryEvent{
		ProviderRef: domain.ProviderRef{Provider: "ses", ID: id}, Kind: domain.DeliveryBounced, BounceType: bounceType,
		Recipients: to, NotificationID: notification,
	}
}

func (f *notifyFixture) run(evs ...domain.DeliveryEvent) error {
	f.dec.note, f.dec.err = providernotices.Notification{Delivery: evs}, nil
	return f.h.Execute(context.Background(), commands.RecordProviderNotification{
		ProviderKey: "ses", Source: "203.0.113.7", Raw: providernotices.Raw{ReceivedAt: time.Now()},
	})
}

func asProblem(t *testing.T, err error) *apperrors.ProblemError {
	t.Helper()
	pe, ok := apperrors.AsProblem(err)
	if !ok {
		t.Fatalf("error = %v, want a problem", err)
	}
	return pe
}

// U9: the command. An unknown provider message ID changes nothing. A repeated
// notification ID changes nothing. A permanent bounce changes the state, writes
// one event, adds a suppression, and writes the audit entries. The same bounce with
// a new notification ID changes nothing and writes no event.
func TestU9_RecordProviderNotification(t *testing.T) {
	f := newNotifyFixture(t)

	if err := f.run(bounce("unknown", "n-0", domain.BouncePermanent, "a@example.test")); err != nil {
		t.Fatal(err)
	}
	if len(f.events.Events()) != 0 || len(f.audit.Entries()) != 0 || len(f.store.Suppressions()) != 0 {
		t.Fatalf("an unknown message ID changed data: %d events, %d entries", len(f.events.Events()), len(f.audit.Entries()))
	}

	ev := bounce("prov-1", "n-1", domain.BouncePermanent, "a@example.test")
	if err := f.run(ev); err != nil {
		t.Fatal(err)
	}
	m, _ := f.msgs.Get(context.Background(), msgID)
	if r := m.Recipients[0]; r.State != domain.RecipientBounced || r.BounceType != domain.BouncePermanent {
		t.Errorf("recipient a = %+v", r)
	}
	if m.Recipients[1].State != domain.RecipientSent || m.State != domain.StateSent {
		t.Errorf("recipient b = %+v, message state = %s", m.Recipients[1], m.State)
	}
	events := f.events.Events()
	if len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	data, _ := events[0].Data.(map[string]any)
	if len(events) != 1 || events[0].Type != domain.EventMessageBounced || data["bounceType"] != domain.BouncePermanent ||
		data["recipientCount"] != 1 || events[0].Subject != "messages/"+string(msgID) {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Actor.ID != "email" {
		t.Errorf("event actor = %+v, want the service client", events[0].Actor)
	}
	sups := f.store.Suppressions()
	if len(sups) != 1 || sups[0].Reason != domain.ReasonBounce || sups[0].Address != "a@example.test" || sups[0].MessageID != string(msgID) {
		t.Fatalf("suppressions = %+v", sups)
	}
	entries := f.audit.Entries()
	if len(entries) != 2 {
		t.Fatalf("audit entries = %+v, want 2", entries)
	}
	var sup, rec audit.Entry
	for _, e := range entries {
		switch e.Action {
		case domain.ActionSuppressionCreate:
			sup = e
		case domain.ActionProviderNotificationReceive:
			rec = e
		}
	}
	if sup.Details["source"] != domain.SourceProviderNotification || sup.Details["reason"] != domain.ReasonBounce || sup.Result != audit.Success {
		t.Errorf("suppression entry = %+v", sup)
	}
	if rec.Target == nil || rec.Target.ID != string(msgID) || rec.Details["provider"] != "ses" || rec.Details["change"] != "bounced" {
		t.Errorf("notification entry = %+v", rec)
	}
	for _, e := range entries {
		if text := e.Summary + e.Action; containsAt(text) {
			t.Errorf("an audit entry has an address: %+v", e)
		}
		for _, v := range e.Details {
			if s, ok := v.(string); ok && containsAt(s) {
				t.Errorf("an audit entry has an address: %+v", e)
			}
		}
	}

	// The same notification ID again: no change.
	if err := f.run(ev); err != nil {
		t.Fatal(err)
	}
	// The same bounce with a new notification ID: no state change, no event, no
	// second suppression, no new audit entry.
	if err := f.run(bounce("prov-1", "n-2", domain.BouncePermanent, "a@example.test")); err != nil {
		t.Fatal(err)
	}
	if len(f.events.Events()) != 1 || len(f.audit.Entries()) != 2 || len(f.store.Suppressions()) != 1 {
		t.Errorf("a repeated bounce changed data: %d events, %d entries, %d suppressions",
			len(f.events.Events()), len(f.audit.Entries()), len(f.store.Suppressions()))
	}
}

func containsAt(s string) bool {
	for _, r := range s {
		if r == '@' {
			return true
		}
	}
	return false
}

func TestRecordProviderNotificationResults(t *testing.T) {
	t.Run("a provider key with no decoder is refused", func(t *testing.T) {
		f := newNotifyFixture(t)
		err := f.h.Execute(context.Background(), commands.RecordProviderNotification{ProviderKey: "smtp", Source: "203.0.113.7"})
		if pe := asProblem(t, err); pe.Status != http.StatusForbidden || pe.Code != commands.CodeNotificationRefused {
			t.Errorf("problem = %+v", pe)
		}
	})
	t.Run("a refused notification is 403 and counts for the source", func(t *testing.T) {
		f := newNotifyFixture(t)
		f.dec.err = providernotices.Refused("signature")
		for range commands.MaxRefusedPerWindow + 1 {
			err := f.h.Execute(context.Background(), commands.RecordProviderNotification{ProviderKey: "ses", Source: "203.0.113.7"})
			if pe := asProblem(t, err); pe.Status != http.StatusForbidden || pe.Detail == "" || pe.Code != commands.CodeNotificationRefused {
				t.Fatalf("problem = %+v", pe)
			}
		}
		if _, ok := f.gate.Admit("203.0.113.7", "ses"); ok {
			t.Error("the source is not limited after the refused requests")
		}
		if _, ok := f.gate.Admit("203.0.113.8", "ses"); !ok {
			t.Error("another source is limited")
		}
	})
	t.Run("a malformed notification is 400", func(t *testing.T) {
		f := newNotifyFixture(t)
		f.dec.err = providernotices.Malformed("ses_json")
		pe := asProblem(t, f.h.Execute(context.Background(), commands.RecordProviderNotification{ProviderKey: "ses"}))
		if pe.Status != http.StatusBadRequest || pe.Code != commands.CodeInvalidNotification {
			t.Errorf("problem = %+v", pe)
		}
	})
	t.Run("a notification with no event is accepted", func(t *testing.T) {
		f := newNotifyFixture(t)
		if err := f.run(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a store that is not available is 503", func(t *testing.T) {
		f := newNotifyFixture(t)
		f.store.FailNext(deliveries.ErrUnavailable)
		pe := asProblem(t, f.run(bounce("prov-1", "n-3", domain.BouncePermanent, "a@example.test")))
		if pe.Status != http.StatusServiceUnavailable {
			t.Errorf("problem = %+v", pe)
		}
	})
	t.Run("a store error is 500", func(t *testing.T) {
		f := newNotifyFixture(t)
		f.store.FailNext(errors.New("boom"))
		err := f.run(bounce("prov-1", "n-4", domain.BouncePermanent, "a@example.test"))
		if _, ok := apperrors.AsProblem(err); ok || err == nil {
			t.Errorf("error = %v, want a plain error", err)
		}
	})
	t.Run("a transient bounce and a complaint", func(t *testing.T) {
		f := newNotifyFixture(t)
		if err := f.run(bounce("prov-1", "n-5", domain.BounceTransient, "a@example.test")); err != nil {
			t.Fatal(err)
		}
		if len(f.store.Suppressions()) != 0 || len(f.events.Events()) != 1 {
			t.Fatalf("a transient bounce: %d suppressions, %d events", len(f.store.Suppressions()), len(f.events.Events()))
		}
		c := domain.DeliveryEvent{
			ProviderRef: domain.ProviderRef{Provider: "ses", ID: "prov-1"}, Kind: domain.DeliveryComplained,
			Recipients: []domain.Address{"a@example.test"}, NotificationID: "n-6",
		}
		if err := f.run(c); err != nil {
			t.Fatal(err)
		}
		sups := f.store.Suppressions()
		if len(sups) != 1 || sups[0].Reason != domain.ReasonComplaint {
			t.Fatalf("suppressions = %+v", sups)
		}
		// A permanent bounce for an address that has a suppression adds none and
		// writes no suppression audit entry.
		n := len(f.audit.Entries())
		if err := f.run(bounce("prov-1", "n-7", domain.BouncePermanent, "a@example.test")); err != nil {
			t.Fatal(err)
		}
		if len(f.store.Suppressions()) != 1 || len(f.audit.Entries()) != n {
			t.Errorf("a second suppression: %d suppressions, %d audit entries (was %d)", len(f.store.Suppressions()), len(f.audit.Entries()), n)
		}
	})
}

func TestNotificationGate(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	g := commands.NewNotificationGate(clock)
	for i := range commands.MaxAcceptedPerSecond {
		if _, ok := g.Admit("1.1.1.1", "ses"); !ok {
			t.Fatalf("request %d is limited", i)
		}
	}
	retry, ok := g.Admit("1.1.1.1", "ses")
	if ok || retry <= 0 {
		t.Errorf("the 51st request in 1 second: ok = %v, retry = %s", ok, retry)
	}
	if _, ok := g.Admit("1.1.1.1", "other"); !ok {
		t.Error("another provider key is limited")
	}
	now = now.Add(1100 * time.Millisecond)
	if _, ok := g.Admit("1.1.1.1", "ses"); !ok {
		t.Error("the window does not end")
	}
	for range commands.MaxRefusedPerWindow + 1 {
		g.Refuse("2.2.2.2")
	}
	if retry, ok := g.Admit("2.2.2.2", "ses"); ok || retry != 10*time.Second {
		t.Errorf("a source with refused requests: ok = %v, retry = %s", ok, retry)
	}
	now = now.Add(11 * time.Second)
	if _, ok := g.Admit("2.2.2.2", "ses"); !ok {
		t.Error("the refused window does not end")
	}
}
