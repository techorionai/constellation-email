package domain

import "time"

// DeliveryKind is the kind of a delivery event of a provider.
type DeliveryKind string

// The kinds of a delivery event.
const (
	DeliveryDelivered  DeliveryKind = "delivered"
	DeliveryBounced    DeliveryKind = "bounced"
	DeliveryComplained DeliveryKind = "complained"
)

// BounceUndetermined is the bounce type of a bounce that has no known class.
const BounceUndetermined = "undetermined"

// DeliveryEvent is the delivery status of a provider for a sent message. It has
// the types of the domain only. It has no subject, no header, and no
// diagnostic text of the provider.
type DeliveryEvent struct {
	// ProviderRef is the reference that the send result of the provider gave.
	ProviderRef ProviderRef
	Kind        DeliveryKind
	// BounceType is permanent, transient, or undetermined. It is set for the
	// kind bounced only.
	BounceType string
	// Recipients are the addresses that the event is about.
	Recipients []Address
	At         time.Time
	// NotificationID is a value that the adapter took from the authenticated
	// part of the notification. The service uses it to ignore a repeated
	// notification.
	NotificationID string
}

// Valid tells whether the kind and the bounce type of the event are values of the
// domain.
func (e DeliveryEvent) Valid() bool {
	switch e.Kind {
	case DeliveryDelivered, DeliveryComplained:
		return e.BounceType == ""
	case DeliveryBounced:
		return e.BounceType == BouncePermanent || e.BounceType == BounceTransient || e.BounceType == BounceUndetermined
	}
	return false
}

// Event types of the delivery events.
const (
	EventMessageDelivered  = "email.message.delivered"
	EventMessageBounced    = "email.message.bounced"
	EventMessageComplained = "email.message.complained"
)

// SourceProviderNotification is the source of a suppression that a provider
// notification makes.
const SourceProviderNotification = "provider_notification"

// Audit data of a provider notification that changes data. The audit writer of
// platform-go permits only letters, digits, and underscores in an action part,
// so the action has an underscore where the contract text has a hyphen.
const (
	ActionProviderNotificationReceive = "email:provider_notification:receive"
)

// recipientRank orders the states that a delivery notification sets. A later
// state is stronger and replaces an earlier state (decision D11). A state that
// is not in the map (pending, failed, suppressed) is not changed by a
// notification.
var recipientRank = map[RecipientState]int{
	RecipientSent: 1, RecipientDelivered: 2, RecipientBounced: 3, RecipientComplained: 4,
}

func (k DeliveryKind) state() RecipientState {
	switch k {
	case DeliveryDelivered:
		return RecipientDelivered
	case DeliveryBounced:
		return RecipientBounced
	default:
		return RecipientComplained
	}
}

func (k DeliveryKind) eventType() string {
	switch k {
	case DeliveryDelivered:
		return EventMessageDelivered
	case DeliveryBounced:
		return EventMessageBounced
	default:
		return EventMessageComplained
	}
}

// DeliveryOutcome is the result of a delivery event for one message.
type DeliveryOutcome struct {
	// Message is the message with the new recipient states.
	Message Message
	// Changed is the number of recipients that changed.
	Changed int
	// Suppressions are the suppressions that the event needs. The store adds
	// only a suppression for an address that has none.
	Suppressions []Suppression
	// Events has one event if a recipient changed, and no event if not.
	Events []MessageEvent
}

// ApplyDelivery applies a delivery event to the recipients of the message
// (decisions D11 and D12). A recipient that the provider accepted can go to a
// stronger state: delivered, then bounced, then complained. A weaker or equal
// state changes nothing. A transient bounce sets the state bounced and adds no
// suppression. A permanent bounce adds a suppression with the reason bounce, and
// a complaint adds one with the reason complaint. An undetermined bounce adds
// none. The event does not change the message state.
func (m Message) ApplyDelivery(ev DeliveryEvent, env SendEnv) DeliveryOutcome {
	m = m.clone()
	want := make(map[string]bool, len(ev.Recipients))
	for _, a := range ev.Recipients {
		want[AddressKey(string(a))] = true
	}
	out := DeliveryOutcome{}
	newState := ev.Kind.state()
	for i := range m.Recipients {
		r := &m.Recipients[i]
		cur, known := recipientRank[r.State]
		if !known || !want[AddressKey(string(r.Address))] {
			continue
		}
		if reason := suppressionReason(ev); reason != "" {
			out.Suppressions = append(out.Suppressions, Suppression{
				ID: env.NewID(), Address: string(r.Address), Reason: reason, MessageID: string(m.ID), CreatedAt: env.Now,
			})
		}
		switch {
		case recipientRank[newState] > cur:
			r.State = newState
			if ev.Kind == DeliveryBounced {
				r.BounceType = ev.BounceType
			}
			out.Changed++
		case newState == RecipientBounced && r.State == RecipientBounced &&
			r.BounceType != BouncePermanent && ev.BounceType == BouncePermanent:
			// A permanent bounce makes an earlier weaker bounce permanent.
			r.BounceType = BouncePermanent
			out.Changed++
		}
	}
	if out.Changed > 0 {
		m.UpdatedAt = env.Now
		out.Events = []MessageEvent{{
			Type: ev.Kind.eventType(), MessageID: m.ID, SenderApp: m.SenderApp, RecipientCount: out.Changed,
			BounceType: ev.BounceType,
		}}
	}
	out.Message = m
	return out
}

// suppressionReason gives the reason of the suppression that an event needs, or
// an empty text if the event needs none.
func suppressionReason(ev DeliveryEvent) string {
	switch {
	case ev.Kind == DeliveryBounced && ev.BounceType == BouncePermanent:
		return ReasonBounce
	case ev.Kind == DeliveryComplained:
		return ReasonComplaint
	}
	return ""
}
