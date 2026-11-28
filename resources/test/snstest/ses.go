package snstest

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
	"github.com/techorionai/constellation-email/internal/ports/providernotices/noticestest"
)

// Form is one of the 2 forms of an SES notification.
type Form int

// The 2 forms. The identity notification has the field notificationType. The event
// publishing with a configuration set has the field eventType.
const (
	FormIdentity Form = iota
	FormEventPublishing
)

// SESPayload returns the JSON of an SES notification for the event. The subject and
// the diagnostic text have the secret of the event.
func SESPayload(form Form, e noticestest.Event, ts time.Time) string {
	key := "notificationType"
	if form == FormEventPublishing {
		key = "eventType"
	}
	stamp := ts.UTC().Format("2006-01-02T15:04:05.000Z")
	recipients := func(field string) []map[string]string {
		var out []map[string]string
		for _, a := range e.Recipients {
			out = append(out, map[string]string{"emailAddress": string(a), "diagnosticCode": "smtp; 550 " + e.Secret})
		}
		return out
	}
	addrs := make([]string, 0, len(e.Recipients))
	for _, a := range e.Recipients {
		addrs = append(addrs, string(a))
	}
	obj := map[string]any{
		"mail": map[string]any{
			"messageId": e.ProviderMessageID, "timestamp": stamp, "source": "sender@example.test",
			"commonHeaders": map[string]any{"subject": e.Secret},
		},
	}
	switch e.Kind {
	case domain.DeliveryDelivered:
		obj[key] = "Delivery"
		obj["delivery"] = map[string]any{"timestamp": stamp, "recipients": addrs, "smtpResponse": "250 " + e.Secret}
	case domain.DeliveryBounced:
		obj[key] = "Bounce"
		bt := map[string]string{
			domain.BouncePermanent: "Permanent", domain.BounceTransient: "Transient", domain.BounceUndetermined: "Undetermined",
		}[e.BounceType]
		obj["bounce"] = map[string]any{
			"bounceType": bt, "bounceSubType": "General", "timestamp": stamp, "feedbackId": "fb-1",
			"bouncedRecipients": recipients("bounced"),
		}
	case domain.DeliveryComplained:
		obj[key] = "Complaint"
		obj["complaint"] = map[string]any{"timestamp": stamp, "feedbackId": "fb-2", "complainedRecipients": recipients("complained")}
	default:
		obj[key] = "Open"
		obj["open"] = map[string]any{"timestamp": stamp}
	}
	b, err := json.Marshal(obj)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// NoticesHarness returns the harness of the notification contract suite for the
// decoder. The decoder must trust this server. Each request is a signed SNS
// message with an SES payload.
func (s *Server) NoticesHarness(dec providernotices.Decoder) noticestest.Harness {
	var seq int
	signed := func(t *testing.T, form Form, e noticestest.Event) providernotices.Raw {
		t.Helper()
		seq++
		now := time.Now()
		m := Notification(fmt.Sprintf("sns-%d-%d", now.UnixNano(), seq), SESPayload(form, e, now), now)
		subject := e.Secret
		m.Subject = &subject
		return providernotices.Raw{
			Headers:    map[string][]string{"Content-Type": {"text/plain; charset=UTF-8"}},
			Body:       s.Default.Sign(m),
			ReceivedAt: now,
		}
	}
	return noticestest.Harness{
		Decoder: dec,
		Authentic: func(t *testing.T, e noticestest.Event) providernotices.Raw {
			return signed(t, FormIdentity, e)
		},
		Tamper: func(t *testing.T, r providernotices.Raw) providernotices.Raw {
			t.Helper()
			var obj map[string]any
			if err := json.Unmarshal(r.Body, &obj); err != nil {
				t.Fatal(err)
			}
			obj["Message"] = strings.Replace(obj["Message"].(string), "messageId", "messageld", 1)
			b, _ := json.Marshal(obj)
			r.Body = b
			return r
		},
		TamperUnsigned: func(t *testing.T, r providernotices.Raw) providernotices.Raw {
			t.Helper()
			var obj map[string]any
			if err := json.Unmarshal(r.Body, &obj); err != nil {
				t.Fatal(err)
			}
			obj["UnsubscribeURL"] = "https://" + Host + "/?Action=Unsubscribe&x=1"
			b, _ := json.Marshal(obj)
			r.Body = b
			return r
		},
		Ignored: func(t *testing.T) providernotices.Raw {
			return signed(t, FormIdentity, noticestest.Event{ProviderMessageID: "msg-open-1", Kind: "open", Recipients: []domain.Address{"a@example.test"}})
		},
	}
}
