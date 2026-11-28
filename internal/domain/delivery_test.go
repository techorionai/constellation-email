package domain_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
)

func deliveryMessage(states ...domain.RecipientState) domain.Message {
	m := domain.Message{ID: "00000000-0000-4000-8000-000000000001", SenderApp: "app", State: domain.StateSent}
	for i, s := range states {
		m.Recipients = append(m.Recipients, domain.Recipient{
			Address: domain.Address(fmt.Sprintf("r%d@example.test", i)), Kind: domain.KindTo, State: s,
		})
	}
	return m
}

func deliveryEnv() domain.SendEnv {
	n := 0
	return domain.SendEnv{Now: time.Unix(1000, 0).UTC(), NewID: func() string { n++; return fmt.Sprintf("s%d", n) }}
}

func event(kind domain.DeliveryKind, bounce string, to ...string) domain.DeliveryEvent {
	e := domain.DeliveryEvent{Kind: kind, BounceType: bounce, NotificationID: "n1", ProviderRef: domain.ProviderRef{Provider: "p", ID: "m1"}}
	for _, a := range to {
		e.Recipients = append(e.Recipients, domain.Address(a))
	}
	return e
}

// U2: the state rules of decision D11. A stronger state replaces a weaker state. A
// weaker or equal state changes nothing and writes no event.
func TestU2_DeliveryStateRules(t *testing.T) {
	for _, tc := range []struct {
		name      string
		from      domain.RecipientState
		ev        domain.DeliveryEvent
		want      domain.RecipientState
		wantEvent string
	}{
		{"delivered after bounced", domain.RecipientBounced, event(domain.DeliveryDelivered, "", "r0@example.test"), domain.RecipientBounced, ""},
		{"bounced after complained", domain.RecipientComplained, event(domain.DeliveryBounced, domain.BouncePermanent, "r0@example.test"), domain.RecipientComplained, ""},
		{"complained after delivered", domain.RecipientDelivered, event(domain.DeliveryComplained, "", "r0@example.test"), domain.RecipientComplained, domain.EventMessageComplained},
		{"delivered after delivered", domain.RecipientDelivered, event(domain.DeliveryDelivered, "", "r0@example.test"), domain.RecipientDelivered, ""},
		{"delivered after sent", domain.RecipientSent, event(domain.DeliveryDelivered, "", "r0@example.test"), domain.RecipientDelivered, domain.EventMessageDelivered},
		{"bounced after delivered", domain.RecipientDelivered, event(domain.DeliveryBounced, domain.BounceTransient, "r0@example.test"), domain.RecipientBounced, domain.EventMessageBounced},
		{"a failed recipient does not change", domain.RecipientFailed, event(domain.DeliveryDelivered, "", "r0@example.test"), domain.RecipientFailed, ""},
		{"a suppressed recipient does not change", domain.RecipientSuppressed, event(domain.DeliveryComplained, "", "r0@example.test"), domain.RecipientSuppressed, ""},
		{"a pending recipient does not change", domain.RecipientPending, event(domain.DeliveryBounced, domain.BouncePermanent, "r0@example.test"), domain.RecipientPending, ""},
		{"the address match ignores the case", domain.RecipientSent, event(domain.DeliveryDelivered, "", "R0@EXAMPLE.TEST"), domain.RecipientDelivered, domain.EventMessageDelivered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := deliveryMessage(tc.from).ApplyDelivery(tc.ev, deliveryEnv())
			if got := out.Message.Recipients[0].State; got != tc.want {
				t.Errorf("state = %s, want %s", got, tc.want)
			}
			if tc.wantEvent == "" {
				if len(out.Events) != 0 || out.Changed != 0 {
					t.Errorf("events = %+v, changed = %d, want none", out.Events, out.Changed)
				}
				return
			}
			if len(out.Events) != 1 || out.Events[0].Type != tc.wantEvent || out.Events[0].RecipientCount != 1 {
				t.Errorf("events = %+v, want one %s", out.Events, tc.wantEvent)
			}
			if out.Message.State != domain.StateSent {
				t.Errorf("the message state is %s, want sent", out.Message.State)
			}
		})
	}

	t.Run("an event changes only the listed recipients and counts them", func(t *testing.T) {
		out := deliveryMessage(domain.RecipientSent, domain.RecipientSent, domain.RecipientBounced).
			ApplyDelivery(event(domain.DeliveryDelivered, "", "r0@example.test", "r2@example.test"), deliveryEnv())
		got := []domain.RecipientState{out.Message.Recipients[0].State, out.Message.Recipients[1].State, out.Message.Recipients[2].State}
		want := []domain.RecipientState{domain.RecipientDelivered, domain.RecipientSent, domain.RecipientBounced}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("recipient %d = %s, want %s", i, got[i], want[i])
			}
		}
		if len(out.Events) != 1 || out.Events[0].RecipientCount != 1 {
			t.Errorf("events = %+v, want one event with 1 recipient", out.Events)
		}
	})

	t.Run("a bounce event has the bounce type", func(t *testing.T) {
		out := deliveryMessage(domain.RecipientSent).ApplyDelivery(event(domain.DeliveryBounced, domain.BounceTransient, "r0@example.test"), deliveryEnv())
		if r := out.Message.Recipients[0]; r.State != domain.RecipientBounced || r.BounceType != domain.BounceTransient {
			t.Errorf("recipient = %+v", r)
		}
		if d := out.Events[0].Data(); d["bounceType"] != domain.BounceTransient || d["recipientCount"] != 1 {
			t.Errorf("event data = %v", d)
		}
	})

	t.Run("the input message does not change", func(t *testing.T) {
		m := deliveryMessage(domain.RecipientSent)
		m.ApplyDelivery(event(domain.DeliveryDelivered, "", "r0@example.test"), deliveryEnv())
		if m.Recipients[0].State != domain.RecipientSent {
			t.Error("ApplyDelivery changed the input message")
		}
	})
}

// U3: the suppression rule of decision D12.
func TestU3_DeliverySuppressionRule(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   domain.DeliveryEvent
		want string
	}{
		{"permanent bounce", event(domain.DeliveryBounced, domain.BouncePermanent, "r0@example.test"), domain.ReasonBounce},
		{"transient bounce", event(domain.DeliveryBounced, domain.BounceTransient, "r0@example.test"), ""},
		{"undetermined bounce", event(domain.DeliveryBounced, domain.BounceUndetermined, "r0@example.test"), ""},
		{"complaint", event(domain.DeliveryComplained, "", "r0@example.test"), domain.ReasonComplaint},
		{"delivery", event(domain.DeliveryDelivered, "", "r0@example.test"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := deliveryMessage(domain.RecipientSent).ApplyDelivery(tc.ev, deliveryEnv())
			if tc.want == "" {
				if len(out.Suppressions) != 0 {
					t.Fatalf("suppressions = %+v, want none", out.Suppressions)
				}
				return
			}
			if len(out.Suppressions) != 1 || out.Suppressions[0].Reason != tc.want || out.Suppressions[0].MessageID != string(out.Message.ID) ||
				out.Suppressions[0].Address != "r0@example.test" || out.Suppressions[0].ID == "" {
				t.Fatalf("suppressions = %+v, want one with the reason %s", out.Suppressions, tc.want)
			}
		})
	}

	t.Run("a complaint for a recipient that is already complained still asks for the suppression", func(t *testing.T) {
		// The store adds a suppression only if the address has none, so the rule
		// can ask again. The state does not change.
		out := deliveryMessage(domain.RecipientComplained).ApplyDelivery(event(domain.DeliveryComplained, "", "r0@example.test"), deliveryEnv())
		if out.Changed != 0 || len(out.Suppressions) != 1 {
			t.Errorf("changed = %d, suppressions = %+v", out.Changed, out.Suppressions)
		}
	})

	t.Run("a recipient that the provider did not accept gets no suppression", func(t *testing.T) {
		out := deliveryMessage(domain.RecipientFailed).ApplyDelivery(event(domain.DeliveryBounced, domain.BouncePermanent, "r0@example.test"), deliveryEnv())
		if len(out.Suppressions) != 0 {
			t.Errorf("suppressions = %+v, want none", out.Suppressions)
		}
	})
}

func TestDeliveryEventValid(t *testing.T) {
	for _, tc := range []struct {
		ev   domain.DeliveryEvent
		want bool
	}{
		{event(domain.DeliveryDelivered, "", "a@example.test"), true},
		{event(domain.DeliveryBounced, domain.BouncePermanent, "a@example.test"), true},
		{event(domain.DeliveryBounced, "", "a@example.test"), false},
		{event(domain.DeliveryComplained, domain.BouncePermanent, "a@example.test"), false},
		{event("open", "", "a@example.test"), false},
	} {
		if got := tc.ev.Valid(); got != tc.want {
			t.Errorf("Valid(%+v) = %v, want %v", tc.ev, got, tc.want)
		}
	}
}
