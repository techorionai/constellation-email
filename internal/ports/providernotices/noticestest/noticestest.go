// Package noticestest is the contract test suite of the provider port
// providernotices.Decoder. Each decoder calls Run in its tests with a Harness for
// its provider. The cases N1 to N10 are for the delivery notifications and N11 to N17 for the
// inbound messages.
package noticestest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
)

// Event describes a notification that the harness makes.
type Event struct {
	// ProviderMessageID is the ID of the sent message.
	ProviderMessageID string
	Kind              domain.DeliveryKind
	// BounceType is permanent, transient, or undetermined for the kind bounced.
	BounceType string
	Recipients []domain.Address
	// Secret is a text that the harness puts in the subject and in the diagnostic
	// text of the provider. It must not appear in a result of the decoder.
	Secret string
}

// Harness connects the suite to a provider.
type Harness struct {
	// Decoder is the decoder under test.
	Decoder providernotices.Decoder
	// Authentic returns an authentic request for the event.
	Authentic func(t *testing.T, e Event) providernotices.Raw
	// Tamper returns the request with one changed byte in the part that the
	// provider authenticates.
	Tamper func(t *testing.T, r providernotices.Raw) providernotices.Raw
	// TamperUnsigned returns the request with a changed ID field outside the
	// authenticated part.
	TamperUnsigned func(t *testing.T, r providernotices.Raw) providernotices.Raw
	// Ignored returns an authentic request of a kind that the service does not
	// use, for example an open event.
	Ignored func(t *testing.T) providernotices.Raw
	// AuthenticInbound returns an authentic request for a received message. It is
	// nil for a provider with no inbound email. Then InboundSkipReason is set.
	AuthenticInbound func(t *testing.T, e InboundEvent) providernotices.Raw
	// InboundSkipReason is the reason why the provider has no inbound email. The
	// suite skips the cases N11 to N17 with it.
	InboundSkipReason string
}

func decode(t *testing.T, h Harness, raw providernotices.Raw) (providernotices.Notification, error) {
	t.Helper()
	if raw.ReceivedAt.IsZero() {
		raw.ReceivedAt = time.Now()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return h.Decoder.Decode(ctx, raw)
}

func one(t *testing.T, n providernotices.Notification) domain.DeliveryEvent {
	t.Helper()
	if len(n.Delivery) != 1 {
		t.Fatalf("the notification has %d events, want 1", len(n.Delivery))
	}
	return n.Delivery[0]
}

func sameRecipients(a []domain.Address, b []domain.Address) bool {
	x, y := make([]string, len(a)), make([]string, len(b))
	for i := range a {
		x[i] = strings.ToLower(string(a[i]))
	}
	for i := range b {
		y[i] = strings.ToLower(string(b[i]))
	}
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// Run runs the cases N1 to N17.
func Run(t *testing.T, h Harness) {
	t.Helper()
	const secret = "SECRET-SUBJECT-xyzzy"
	delivered := Event{
		ProviderMessageID: "msg-delivered-1", Kind: domain.DeliveryDelivered, Secret: secret,
		Recipients: []domain.Address{"a@example.test", "b@example.test"},
	}

	t.Run("N1_delivered", func(t *testing.T) {
		n, err := decode(t, h, h.Authentic(t, delivered))
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		ev := one(t, n)
		if ev.Kind != domain.DeliveryDelivered || ev.ProviderRef.ID != delivered.ProviderMessageID || !sameRecipients(ev.Recipients, delivered.Recipients) {
			t.Errorf("event = %+v", ev)
		}
		if ev.NotificationID == "" || ev.ProviderRef.Provider == "" {
			t.Errorf("the event has no notification ID or no provider: %+v", ev)
		}
	})

	for _, tc := range []struct {
		name string
		ev   Event
		want string
	}{
		{"N2_permanent_bounce", Event{ProviderMessageID: "msg-b-1", Kind: domain.DeliveryBounced, BounceType: domain.BouncePermanent, Recipients: []domain.Address{"a@example.test"}}, domain.BouncePermanent},
		{"N3_transient_bounce", Event{ProviderMessageID: "msg-b-2", Kind: domain.DeliveryBounced, BounceType: domain.BounceTransient, Recipients: []domain.Address{"a@example.test"}}, domain.BounceTransient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.ev.Secret = secret
			n, err := decode(t, h, h.Authentic(t, tc.ev))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			ev := one(t, n)
			if ev.Kind != domain.DeliveryBounced || ev.BounceType != tc.want || ev.ProviderRef.ID != tc.ev.ProviderMessageID {
				t.Errorf("event = %+v", ev)
			}
		})
	}

	t.Run("N4_complaint", func(t *testing.T) {
		e := Event{ProviderMessageID: "msg-c-1", Kind: domain.DeliveryComplained, Recipients: []domain.Address{"a@example.test"}, Secret: secret}
		n, err := decode(t, h, h.Authentic(t, e))
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if ev := one(t, n); ev.Kind != domain.DeliveryComplained || ev.ProviderRef.ID != e.ProviderMessageID {
			t.Errorf("event = %+v", ev)
		}
	})

	t.Run("N5_changed_byte_is_refused", func(t *testing.T) {
		_, err := decode(t, h, h.Tamper(t, h.Authentic(t, delivered)))
		if !errors.Is(err, providernotices.ErrRefused) {
			t.Fatalf("error = %v, want ErrRefused", err)
		}
	})

	t.Run("N6_not_json", func(t *testing.T) {
		_, err := decode(t, h, providernotices.Raw{Body: []byte("this is not json")})
		if !errors.Is(err, providernotices.ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})

	t.Run("N7_unused_kind", func(t *testing.T) {
		n, err := decode(t, h, h.Ignored(t))
		if err != nil || len(n.Delivery) != 0 {
			t.Fatalf("result = %+v, error = %v, want no event and no error", n, err)
		}
	})

	t.Run("N8_same_notification_two_times", func(t *testing.T) {
		raw := h.Authentic(t, delivered)
		first, err1 := decode(t, h, raw)
		second, err2 := decode(t, h, raw)
		if err1 != nil || err2 != nil {
			t.Fatalf("errors: %v, %v", err1, err2)
		}
		a, b := one(t, first), one(t, second)
		if a.NotificationID == "" || a.NotificationID != b.NotificationID {
			t.Errorf("the notification IDs are %q and %q, want the same ID", a.NotificationID, b.NotificationID)
		}
	})

	t.Run("N9_no_provider_data_in_the_event", func(t *testing.T) {
		n, err := decode(t, h, h.Authentic(t, delivered))
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		ev := one(t, n)
		checkFields(t, reflect.TypeOf(ev))
		if text := fmt.Sprintf("%+v", n); strings.Contains(text, secret) {
			t.Errorf("the event has the subject or the diagnostic text: %s", text)
		}
		_, err = decode(t, h, h.Tamper(t, h.Authentic(t, delivered)))
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("the error has provider text: %v", err)
		}
	})

	t.Run("N10_changed_id_outside_the_authenticated_part", func(t *testing.T) {
		raw := h.Authentic(t, delivered)
		base, err := decode(t, h, raw)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		n, err := decode(t, h, h.TamperUnsigned(t, raw))
		switch {
		case errors.Is(err, providernotices.ErrRefused):
		case err != nil:
			t.Fatalf("error = %v, want ErrRefused or the same notification ID", err)
		case one(t, n).NotificationID != one(t, base).NotificationID:
			t.Errorf("the notification ID changed with a field that is not authenticated")
		}
	})

	runInbound(t, h)
}

// checkFields checks that each field of the event has a standard type, a domain
// type, or time.Time, and no provider type.
func checkFields(t *testing.T, typ reflect.Type) {
	t.Helper()
	for i := range typ.NumField() {
		f := typ.Field(i)
		ft := f.Type
		for ft.Kind() == reflect.Slice || ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		pkg := ft.PkgPath()
		if pkg != "" && pkg != "time" && pkg != "github.com/techorionai/constellation-email/internal/domain" {
			t.Errorf("the field %s has the type %s of the package %s", f.Name, ft, pkg)
		}
		if ft.Kind() == reflect.Struct && pkg != "time" && pkg != "github.com/techorionai/constellation-email/internal/domain" {
			t.Errorf("the field %s has a struct type that is not a domain type", f.Name)
		}
	}
}
