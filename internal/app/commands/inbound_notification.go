package commands

import (
	"context"
	"fmt"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"

	"github.com/techorionai/constellation-email/internal/domain"
	portinbound "github.com/techorionai/constellation-email/internal/ports/inbound"
)

// validReceipt tells whether the receipt has the data that the store needs.
func validReceipt(r domain.InboundReceipt) bool {
	if r.NotificationID == "" || r.ProviderRef.Provider == "" || r.ProviderRef.ID == "" {
		return false
	}
	if n := len(r.Recipients); n < 1 || n > domain.MaxInboundRecipients {
		return false
	}
	return len(r.Content.Raw) > 0 || r.Content.Ref != nil
}

// applyInbound stores each receipt with the state pending in the transaction of
// the notice. The processor reads the content later (decision D8). A repeated
// notice ID and a repeated provider message ID change nothing.
func (h *RecordProviderNotificationHandler) applyInbound(ctx context.Context, provider string, receivedAt time.Time, receipts []domain.InboundReceipt) error {
	now := timestamp(h.d.Now)
	var created bool
	for _, r := range receipts {
		if !validReceipt(r) {
			continue
		}
		isNew, err := h.d.Store.Record(ctx, provider, r.NotificationID, receivedAt)
		if err != nil {
			return err
		}
		if !isNew {
			continue
		}
		id, err := h.d.NewID()
		if err != nil {
			return fmt.Errorf("make the ID of the inbound message: %w", err)
		}
		r.ReceivedAt = receiveTime(r.ReceivedAt, receivedAt, now)
		added, err := h.d.Inbound.Insert(ctx, portinbound.New{ID: id, Receipt: r, Now: now})
		if err != nil {
			return err
		}
		if !added {
			continue
		}
		created = true
		if err := h.d.writeAudit(ctx, audit.Entry{
			Action: domain.ActionProviderNotificationReceive, Target: &audit.Target{Type: domain.TargetInboundMessage, ID: id},
			Summary: "Provider notification received",
			Details: map[string]any{"provider": provider, "change": domain.InboundChangeReceived},
			Time:    now,
		}); err != nil {
			return err
		}
	}
	if created {
		h.d.Tx.AfterCommit(ctx, func(context.Context) { h.d.NotifyInbound() })
	}
	return nil
}

// receiveTime returns the received time of a message (decision D22). It is the
// receipt time that the provider gave. The arrival time of the notice is the
// maximum, so a receipt time in the future does not move the clock of the max age.
// A zero receipt time gives the arrival time. A late redelivery of a notice keeps
// the receipt time.
func receiveTime(receipt, arrival, now time.Time) time.Time {
	at := receipt
	if at.IsZero() || at.After(arrival) {
		at = arrival
	}
	return timestampOf(at, now)
}

// timestampOf returns the time that the database keeps for the notice time, or
// the fallback for a zero time.
func timestampOf(t, fallback time.Time) time.Time {
	if t.IsZero() {
		return fallback
	}
	return t.UTC().Truncate(time.Microsecond)
}
