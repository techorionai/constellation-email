package sesnotify_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/adapters/sesnotify"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
)

const secret = "SECRET-SUBJECT-xyzzy"

func payload(key, kind, body string) []byte {
	return []byte(fmt.Sprintf(`{%q:%q,"mail":{"messageId":"m-1","commonHeaders":{"subject":%q}},%s}`, key, kind, secret, body))
}

// U8: the SES JSON in the 2 forms for the 3 kinds gives equal domain events. A
// bounce with an address in diagnosticCode and a subject in commonHeaders gives
// an event and no error that has the subject or the diagnostic text.
func TestU8_DecodeBothForms(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	bodies := map[string]string{
		"Delivery": `"delivery":{"timestamp":"2026-01-02T03:04:05.000Z","recipients":["a@example.test","B@example.test"],"smtpResponse":"250 ` + secret + `"}`,
		"Bounce": `"bounce":{"bounceType":"Permanent","bounceSubType":"General","timestamp":"2026-01-02T03:04:05.000Z",` +
			`"bouncedRecipients":[{"emailAddress":"a@example.test","diagnosticCode":"smtp; 550 5.1.1 user@leak.test ` + secret + `"}]}`,
		"Complaint": `"complaint":{"timestamp":"2026-01-02T03:04:05.000Z","complainedRecipients":[{"emailAddress":"a@example.test"}]}`,
	}
	for kind, body := range bodies {
		t.Run(kind, func(t *testing.T) {
			var events []domain.DeliveryEvent
			for _, key := range []string{"notificationType", "eventType"} {
				n, err := sesnotify.New().DecodePayload(context.Background(), payload(key, kind, body), "sns-1", time.Now())
				if err != nil || len(n.Delivery) != 1 {
					t.Fatalf("%s: result = %+v, error = %v", key, n, err)
				}
				events = append(events, n.Delivery[0])
			}
			if !reflect.DeepEqual(events[0], events[1]) {
				t.Errorf("the 2 forms give different events:\n%+v\n%+v", events[0], events[1])
			}
			ev := events[0]
			if ev.ProviderRef != (domain.ProviderRef{Provider: "ses", ID: "m-1"}) || ev.NotificationID != "sns-1" || !ev.At.Equal(at) {
				t.Errorf("event = %+v", ev)
			}
			if text := fmt.Sprintf("%+v", ev); strings.Contains(text, secret) || strings.Contains(text, "leak.test") {
				t.Errorf("the event has the subject or the diagnostic text: %s", text)
			}
		})
	}

	t.Run("kinds and bounce types", func(t *testing.T) {
		for in, want := range map[string]string{
			"Permanent": domain.BouncePermanent, "Transient": domain.BounceTransient, "Undetermined": domain.BounceUndetermined, "Other": domain.BounceUndetermined,
		} {
			body := `"bounce":{"bounceType":"` + in + `","bouncedRecipients":[{"emailAddress":"a@example.test"}]}`
			n, err := sesnotify.New().DecodePayload(context.Background(), payload("notificationType", "Bounce", body), "id", time.Now())
			if err != nil || n.Delivery[0].Kind != domain.DeliveryBounced || n.Delivery[0].BounceType != want {
				t.Errorf("%s: result = %+v, error = %v, want %s", in, n, err, want)
			}
		}
	})

	t.Run("a kind that the service does not use", func(t *testing.T) {
		n, err := sesnotify.New().DecodePayload(context.Background(), payload("eventType", "Open", `"open":{"timestamp":"x"}`), "id", time.Now())
		if err != nil || len(n.Delivery) != 0 {
			t.Errorf("result = %+v, error = %v", n, err)
		}
	})

	t.Run("a payload that cannot be decoded", func(t *testing.T) {
		for name, in := range map[string][]byte{
			"not JSON":                []byte("nope"),
			"no bounce object":        payload("notificationType", "Bounce", `"x":1`),
			"no recipients":           payload("notificationType", "Delivery", `"delivery":{"recipients":[]}`),
			"no message ID":           []byte(`{"notificationType":"Delivery","mail":{},"delivery":{"recipients":["a@example.test"]}}`),
			"recipient is no address": payload("notificationType", "Delivery", `"delivery":{"recipients":["not an address"]}`),
		} {
			_, err := sesnotify.New().DecodePayload(context.Background(), in, "id", time.Now())
			if !errors.Is(err, providernotices.ErrMalformed) {
				t.Errorf("%s: error = %v, want ErrMalformed", name, err)
			}
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error has payload text: %v", name, err)
			}
		}
	})
}
