package commands_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	platformmock "github.com/techorionai/constellation-platform-go/resources/test/mock"

	memadapter "github.com/techorionai/constellation-email/internal/adapters/memory"
	"github.com/techorionai/constellation-email/internal/app/commands"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inbound"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
)

func inboundFixture(t *testing.T, enabled bool) (*commands.RecordProviderNotificationHandler, *fakeDecoder, *memadapter.Inbound, *platformmock.AuditWriter, *int) {
	t.Helper()
	msgs := memadapter.NewMessages()
	store := memadapter.NewDeliveries(msgs)
	in := memadapter.NewInbound()
	audit := &platformmock.AuditWriter{}
	dec := &fakeDecoder{}
	tx := &platformmock.Transactor{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := func() time.Time { return time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC) }
	refusals, err := commands.NewRefusals(commands.RefusalsDeps{
		Tx: tx, Writer: audit, Limiter: commands.NewRefusedLimiter(1000, nil), Log: log, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	base := commands.Base{
		Tx: tx, Audit: audit, Refusals: refusals, Log: log, Now: now, ClientID: "email",
		NewID: func() (string, error) { n++; return fmt.Sprintf("00000000-0000-7000-8000-%012d", n), nil },
	}
	woke := 0
	h, err := commands.NewRecordProviderNotification(commands.RecordProviderNotificationDeps{
		Base: base, Decoders: providernotices.Static{"ses": dec}, Store: store, Gate: commands.NewNotificationGate(nil),
		Events: &platformmock.OutboxWriter{}, Inbound: in, InboundEnabled: enabled, NotifyInbound: func() { woke++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	return h, dec, in, audit, &woke
}

func receipt(notification, providerID string) domain.InboundReceipt {
	return domain.InboundReceipt{
		NotificationID: notification, ProviderRef: domain.ProviderRef{Provider: "ses", ID: providerID},
		Recipients: []domain.Address{"a@example.test"}, Content: domain.InboundContent{Raw: []byte("Subject: x\r\n\r\nb")},
	}
}

func runInbound(h *commands.RecordProviderNotificationHandler, dec *fakeDecoder, rs ...domain.InboundReceipt) error {
	dec.note, dec.err = providernotices.Notification{Inbound: rs}, nil
	return h.Execute(context.Background(), commands.RecordProviderNotification{
		ProviderKey: "ses", Source: "203.0.113.7", Raw: providernotices.Raw{ReceivedAt: time.Now()},
	})
}

// U11: the command with inbound on. A receipt gives one pending row and one audit
// entry. The same receipt again, and a second notice ID for the same provider
// message ID, change nothing. With inbound off the command ignores the receipt.
func TestU11_RecordInboundReceipt(t *testing.T) {
	h, dec, in, audit, woke := inboundFixture(t, true)
	if err := runInbound(h, dec, receipt("n-1", "m-1")); err != nil {
		t.Fatal(err)
	}
	ids := in.IDs()
	if len(ids) != 1 || len(audit.Entries()) != 1 || *woke != 1 {
		t.Fatalf("rows = %d, entries = %d, wakes = %d, want 1, 1, 1", len(ids), len(audit.Entries()), *woke)
	}
	row, _ := in.Row(ids[0])
	if row.State != domain.InboundPending {
		t.Errorf("state = %q", row.State)
	}
	e := audit.Entries()[0]
	if e.Action != domain.ActionProviderNotificationReceive || e.Target == nil || e.Target.Type != domain.TargetInboundMessage {
		t.Errorf("entry = %+v", e)
	}
	if text := fmt.Sprintf("%+v", e); strings.Contains(text, "example.test") || strings.Contains(text, "Subject") {
		t.Errorf("the audit entry has an address or a subject: %s", text)
	}
	// The same notice ID again.
	if err := runInbound(h, dec, receipt("n-1", "m-1")); err != nil {
		t.Fatal(err)
	}
	// A second notice ID for the same provider message ID.
	if err := runInbound(h, dec, receipt("n-2", "m-1")); err != nil {
		t.Fatal(err)
	}
	if len(in.IDs()) != 1 || len(audit.Entries()) != 1 || *woke != 1 {
		t.Fatalf("rows = %d, entries = %d, wakes = %d, want 1, 1, 1", len(in.IDs()), len(audit.Entries()), *woke)
	}
	// A receipt with no recipient is not stored.
	bad := receipt("n-3", "m-3")
	bad.Recipients = nil
	if err := runInbound(h, dec, bad); err != nil || len(in.IDs()) != 1 {
		t.Fatalf("a receipt with no recipient: %v, rows = %d", err, len(in.IDs()))
	}

	off, decOff, inOff, auditOff, _ := inboundFixture(t, false)
	if err := runInbound(off, decOff, receipt("n-1", "m-1")); err != nil {
		t.Fatal(err)
	}
	if len(inOff.IDs()) != 0 || len(auditOff.Entries()) != 0 {
		t.Fatalf("inbound off: rows = %d, entries = %d", len(inOff.IDs()), len(auditOff.Entries()))
	}
}

// R5 (decision D22): the received time is the receipt time of the provider, with
// the arrival time of the notice as the maximum. A zero receipt time gives the
// arrival time. A late redelivery keeps the receipt time.
func TestReceivedTimeRule(t *testing.T) {
	arrival := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		receipt time.Time
		want    time.Time
	}{
		{"receipt before the arrival", arrival.Add(-3 * time.Hour), arrival.Add(-3 * time.Hour)},
		{"receipt after the arrival", arrival.Add(time.Hour), arrival},
		{"zero receipt", time.Time{}, arrival},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, dec, in, _, _ := inboundFixture(t, true)
			r := receipt("n-1", "m-1")
			r.ReceivedAt = tc.receipt
			dec.note, dec.err = providernotices.Notification{Inbound: []domain.InboundReceipt{r}}, nil
			if err := h.Execute(context.Background(), commands.RecordProviderNotification{
				ProviderKey: "ses", Source: "203.0.113.7", Raw: providernotices.Raw{ReceivedAt: arrival},
			}); err != nil {
				t.Fatal(err)
			}
			ids := in.IDs()
			if len(ids) != 1 {
				t.Fatalf("rows = %d", len(ids))
			}
			c, err := in.Claim(context.Background(), arrival.Add(time.Hour), time.Minute, 10)
			if err != nil {
				t.Fatal(err)
			}
			if !c.ReceivedAt.Equal(tc.want) {
				t.Errorf("received at = %s, want %s", c.ReceivedAt, tc.want)
			}
		})
	}
}

var _ inbound.Store = (*memadapter.Inbound)(nil)
