package commands

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/outbox"
	"github.com/techorionai/constellation-platform-go/transaction"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/deliveries"
	portinbound "github.com/techorionai/constellation-email/internal/ports/inbound"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
)

// Codes of the Problem of a provider notification.
const (
	CodeNotificationRefused = "notification_refused"
	CodeInvalidNotification = "invalid_notification"
	CodeTooManyRequests     = "too_many_requests"
)

// Limits of the provider notification route (decision D9). The refused limit
// counts the refused requests of one client address. The accepted limit counts
// the requests of one provider key. Both are fixed windows in the memory of the
// process.
const (
	RefusedLimitWindow     = 10 * time.Second
	MaxRefusedPerWindow    = 5
	MaxAcceptedPerSecond   = 50
	maxTrackedSources      = 10000
	maxTrackedKeys         = 1000
	notificationRetryAfter = 10 * time.Second
	unknownProviderLabel   = "unknown"
)

// NotificationGate limits the requests of the provider notification route. A
// source with more than MaxRefusedPerWindow refused requests in the last 10
// seconds gets 429. A provider key gets 429 when it has more than
// MaxAcceptedPerSecond requests in one second. The gate does not depend on the
// provider.
type NotificationGate struct {
	now func() time.Time

	mu       sync.Mutex
	refused  map[string]*window
	accepted map[string]*window
}

type window struct {
	start time.Time
	count int
}

// NewNotificationGate makes a gate. A nil now means time.Now.
func NewNotificationGate(now func() time.Time) *NotificationGate {
	if now == nil {
		now = time.Now
	}
	return &NotificationGate{now: now, refused: map[string]*window{}, accepted: map[string]*window{}}
}

// Admit tells whether a request of the source for the provider key can go on.
// It counts the request for the provider key. The gate keeps a limited number of
// keys. A request for a key that no decoder has is a refused request, so the
// limit of the source stops a flood of random keys.
func (g *NotificationGate) Admit(source, providerKey string) (retryAfter time.Duration, ok bool) {
	source = sourceKey(source)
	t := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if w := g.refused[source]; w != nil && t.Sub(w.start) < RefusedLimitWindow && w.count > MaxRefusedPerWindow {
		return notificationRetryAfter, false
	}
	w := g.accepted[providerKey]
	if w == nil || t.Sub(w.start) >= time.Second {
		if len(g.accepted) >= maxTrackedKeys {
			for k, v := range g.accepted {
				if t.Sub(v.start) >= time.Second {
					delete(g.accepted, k)
				}
			}
			if len(g.accepted) >= maxTrackedKeys {
				clear(g.accepted)
			}
		}
		w = &window{start: t}
		g.accepted[providerKey] = w
	}
	w.count++
	if w.count > MaxAcceptedPerSecond {
		return time.Second, false
	}
	return 0, true
}

// sourceKey is the key of a client address in the refused limit. An IPv6 address
// is one key for its /64 network, because one client can use all addresses of
// the network. An IPv4 address and a text that is not an address stay as they
// are.
func sourceKey(source string) string {
	a, err := netip.ParseAddr(source)
	if err != nil || a.Is4() || a.Is4In6() {
		return source
	}
	p, err := a.Prefix(64)
	if err != nil {
		return source
	}
	return p.String()
}

// Refuse counts a refused request of the source. A request that the route
// rejects before the decoder accepts it is a refused request: the media type, the
// size, the headers, and the body format. Only a request that the decoder
// accepts is not refused.
func (g *NotificationGate) Refuse(source string) {
	source = sourceKey(source)
	t := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	w := g.refused[source]
	if w == nil || t.Sub(w.start) >= RefusedLimitWindow {
		if len(g.refused) >= maxTrackedSources {
			for k, v := range g.refused {
				if t.Sub(v.start) >= RefusedLimitWindow {
					delete(g.refused, k)
				}
			}
			if len(g.refused) >= maxTrackedSources {
				clear(g.refused)
			}
		}
		w = &window{start: t}
		g.refused[source] = w
	}
	w.count++
}

// TooManyRequests makes the 429 error with the Retry-After value.
func TooManyRequests(retryAfter time.Duration) error {
	p := apperrors.NewProblem(http.StatusTooManyRequests, CodeTooManyRequests, "Too many requests. Try again later.")
	p.RetryAfter = retryAfter
	return p
}

// RecordProviderNotificationDeps are the dependencies of the command.
type RecordProviderNotificationDeps struct {
	Base
	// Decoders gives the decoder of a provider key.
	Decoders providernotices.Registry
	Store    deliveries.Store
	Gate     *NotificationGate
	// Inbound stores the received messages. It is nil when the service has no
	// inbound store. InboundEnabled must then be false.
	Inbound portinbound.Store
	// InboundEnabled turns on the storage of received messages. If it is false,
	// the command ignores each receipt.
	InboundEnabled bool
	// NotifyInbound tells the processor about a new row. It runs after the commit.
	// A nil value does nothing.
	NotifyInbound func()
	// Events writes the delivery events in the transaction of the change.
	Events outbox.Writer
	// NotifyEvents tells the event relay about a new row. It runs after the
	// commit. A nil value does nothing.
	NotifyEvents func()
}

// RecordProviderNotification is the command of a request of a provider.
type RecordProviderNotification struct {
	// ProviderKey is the key from the path.
	ProviderKey string
	Raw         providernotices.Raw
	// Source is the client address of the request, as text.
	Source string
}

// RecordProviderNotificationHandler runs RecordProviderNotification. It has no
// provider name, no provider header name, and no provider check. The decoder of
// the provider key does the check.
type RecordProviderNotificationHandler struct {
	d       RecordProviderNotificationDeps
	results metric.Int64Counter
}

// NewRecordProviderNotification makes the handler.
func NewRecordProviderNotification(d RecordProviderNotificationDeps) (*RecordProviderNotificationHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	if d.Decoders == nil || d.Store == nil || d.Gate == nil || d.Events == nil {
		return nil, errors.New("make the provider notification command: the decoders, the store, the gate, and the event writer are required")
	}
	if d.NotifyEvents == nil {
		d.NotifyEvents = func() {}
	}
	if d.NotifyInbound == nil {
		d.NotifyInbound = func() {}
	}
	if d.InboundEnabled && d.Inbound == nil {
		return nil, errors.New("make the provider notification command: the inbound store is required when inbound email is on")
	}
	results, err := otel.Meter("email").Int64Counter("constellation.email.provider_notifications",
		metric.WithUnit("{notification}"),
		metric.WithDescription("Provider notifications by provider key and result."))
	if err != nil {
		return nil, fmt.Errorf("make the provider notification counter: %w", err)
	}
	return &RecordProviderNotificationHandler{d: d, results: results}, nil
}

func (h *RecordProviderNotificationHandler) count(ctx context.Context, provider, result string) {
	h.results.Add(context.WithoutCancel(ctx), 1,
		metric.WithAttributes(attribute.String("provider", provider), attribute.String("result", result)))
}

// refuse counts the refusal and writes the security log entry. The log entry has
// the provider key (only a configured key), the source address, and a fixed
// reason code. It has no body, no header, and no text of the provider.
func (h *RecordProviderNotificationHandler) refuse(ctx context.Context, cmd RecordProviderNotification, label, reason string) error {
	h.d.Gate.Refuse(cmd.Source)
	h.count(ctx, label, "refused")
	h.d.Log.WarnContext(ctx, "a provider notification is refused", "provider", label, "source", cmd.Source, "reason", reason)
	return apperrors.NewProblem(http.StatusForbidden, CodeNotificationRefused, "The notification is refused.")
}

// Execute decodes the request with the decoder of the provider key and applies
// the delivery events. A key with no decoder gives the same result as a request
// that is not authentic.
func (h *RecordProviderNotificationHandler) Execute(ctx context.Context, cmd RecordProviderNotification) error {
	decoder, ok := h.d.Decoders.Decoder(cmd.ProviderKey)
	if !ok {
		return h.refuse(ctx, cmd, unknownProviderLabel, "provider_not_configured")
	}
	label := cmd.ProviderKey
	note, err := decoder.Decode(ctx, cmd.Raw)
	switch {
	case errors.Is(err, providernotices.ErrRefused):
		return h.refuse(ctx, cmd, label, providernotices.Reason(err))
	case errors.Is(err, providernotices.ErrUnavailable):
		// A failure that can pass. The sender can send the notification again.
		h.count(ctx, label, "unavailable")
		h.d.Log.WarnContext(ctx, "a provider notification decoder is not available", "provider", label, "reason", providernotices.Reason(err))
		return apperrors.NewUnavailable()
	case errors.Is(err, providernotices.ErrMalformed):
		h.d.Gate.Refuse(cmd.Source)
		h.count(ctx, label, "malformed")
		h.d.Log.InfoContext(ctx, "a provider notification is malformed", "provider", label, "reason", providernotices.Reason(err))
		return apperrors.NewBadRequest(CodeInvalidNotification, "The notification is not valid.")
	case err != nil:
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return apperrors.NewUnavailable()
		}
		h.d.Log.ErrorContext(ctx, "a provider notification decoder failed", "provider", label)
		return errors.New("decode the provider notification: the decoder failed")
	}
	if !h.d.InboundEnabled {
		note.Inbound = nil
	}
	if len(note.Delivery) == 0 && len(note.Inbound) == 0 {
		h.count(ctx, label, "ignored")
		return nil
	}
	err = h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := h.apply(ctx, label, cmd.Raw.ReceivedAt, note.Delivery); err != nil {
			return err
		}
		return h.applyInbound(ctx, label, cmd.Raw.ReceivedAt, note.Inbound)
	}, transaction.Name("record_provider_notification"))
	if err != nil {
		unavailable := errors.Is(err, deliveries.ErrUnavailable) || h.d.Store.Unavailable(err)
		h.count(ctx, label, "error")
		return h.d.failure(ctx, "provider notification", err, unavailable)
	}
	h.count(ctx, label, "accepted")
	return nil
}

func (h *RecordProviderNotificationHandler) apply(ctx context.Context, provider string, receivedAt time.Time, evs []domain.DeliveryEvent) error {
	now := timestamp(h.d.Now)
	var idErr error
	env := domain.SendEnv{Now: now, NewID: func() string {
		id, err := h.d.NewID()
		if err != nil {
			idErr = err
		}
		return id
	}}
	recorded := map[string]bool{}
	for _, ev := range evs {
		if !ev.Valid() || ev.NotificationID == "" || ev.ProviderRef.ID == "" {
			continue
		}
		if !recorded[ev.NotificationID] {
			isNew, err := h.d.Store.Record(ctx, provider, ev.NotificationID, receivedAt)
			if err != nil {
				return err
			}
			if !isNew {
				// A repeated notification changes nothing. Its other events have
				// the same ID and are repeated too.
				return nil
			}
			recorded[ev.NotificationID] = true
		}
		msg, err := h.d.Store.LockMessage(ctx, ev.ProviderRef)
		if errors.Is(err, deliveries.ErrNotFound) {
			// The retention job deleted the message.
			continue
		}
		if err != nil {
			return err
		}
		out := msg.ApplyDelivery(ev, env)
		if idErr != nil {
			return fmt.Errorf("make the suppression ID: %w", idErr)
		}
		if err := h.write(ctx, provider, ev, out, now); err != nil {
			return err
		}
	}
	return nil
}

func (h *RecordProviderNotificationHandler) write(ctx context.Context, provider string, ev domain.DeliveryEvent, out domain.DeliveryOutcome, now time.Time) error {
	if out.Changed > 0 {
		if err := h.d.Store.WriteRecipients(ctx, out.Message); err != nil {
			return err
		}
		events := make([]outbox.Event, 0, len(out.Events))
		for _, e := range out.Events {
			events = append(events, outbox.Event{Type: e.Type, Subject: e.Subject(), Data: e.Data(), Actor: outbox.ServiceActor(h.d.ClientID)})
		}
		if err := h.d.Events.Write(ctx, events...); err != nil {
			return fmt.Errorf("write the events: %w", err)
		}
		h.d.Tx.AfterCommit(ctx, func(context.Context) { h.d.NotifyEvents() })
	}
	var created []string
	for _, s := range out.Suppressions {
		added, err := h.d.Store.AddSuppression(ctx, s)
		if err != nil {
			return err
		}
		if !added {
			continue
		}
		created = append(created, s.ID)
		// A suppression has an audit entry with no address.
		if err := h.d.writeAudit(ctx, audit.Entry{
			Action: ActionSuppressionCreate, Target: &audit.Target{Type: TargetSuppression, ID: s.ID},
			Summary: "Suppression created",
			Details: map[string]any{"suppressionId": s.ID, "reason": s.Reason, "source": domain.SourceProviderNotification},
			Time:    now,
		}); err != nil {
			return err
		}
	}
	if out.Changed == 0 && len(created) == 0 {
		return nil
	}
	details := map[string]any{"provider": provider, "change": string(ev.Kind), "recipientCount": out.Changed}
	if len(created) > 0 {
		details["suppressionIds"] = created
	}
	return h.d.writeAudit(ctx, audit.Entry{
		Action: domain.ActionProviderNotificationReceive, Target: &audit.Target{Type: TargetMessage, ID: string(out.Message.ID)},
		Summary: "Provider notification received", Details: details, Time: now,
	})
}
