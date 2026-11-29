package snstest

import (
	"encoding/base64"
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
		AuthenticInbound: func(t *testing.T, e noticestest.InboundEvent) providernotices.Raw {
			t.Helper()
			seq++
			now := time.Now()
			m := Notification(fmt.Sprintf("sns-in-%d-%d", now.UnixNano(), seq), SESReceivedPayload(e, now), now)
			return providernotices.Raw{
				Headers:    map[string][]string{"Content-Type": {"text/plain; charset=UTF-8"}},
				Body:       s.Default.Sign(m),
				ReceivedAt: now,
			}
		},
	}
}

// The store location that the inbound harness uses for a stored message. The
// decoder under test must permit this bucket and this prefix.
const (
	InboundBucket = "inbound-mail-bucket"
	InboundPrefix = "mail/"
)

var sesVerdictStatus = map[domain.Verdict]string{
	domain.VerdictPass: "PASS", domain.VerdictFail: "FAIL", domain.VerdictGray: "GRAY",
	domain.VerdictUnavailable: "PROCESSING_FAILED", domain.VerdictNone: "DISABLED",
}

// SESReceivedPayload returns the JSON of an SES notification of a received
// message. The notice has the subject of the event in the common headers.
func SESReceivedPayload(e noticestest.InboundEvent, ts time.Time) string {
	stamp := ts.UTC().Format("2006-01-02T15:04:05.000Z")
	addrs := make([]string, 0, len(e.Recipients))
	for _, a := range e.Recipients {
		addrs = append(addrs, string(a))
	}
	verdict := func(v domain.Verdict) map[string]string { return map[string]string{"status": sesVerdictStatus[v]} }
	action := map[string]any{"type": "SNS", "topicArn": TopicARN, "encoding": "BASE64"}
	obj := map[string]any{
		"notificationType": "Received",
		"mail": map[string]any{
			"messageId": e.ProviderMessageID, "timestamp": stamp, "source": "sender@example.test", "destination": addrs,
			"commonHeaders": map[string]any{"subject": e.Secret},
		},
		"receipt": map[string]any{
			"timestamp": stamp, "recipients": addrs, "spamVerdict": verdict(e.Verdicts.Spam), "virusVerdict": verdict(e.Verdicts.Virus),
			"spfVerdict": verdict(e.Verdicts.SPF), "dkimVerdict": verdict(e.Verdicts.DKIM), "dmarcVerdict": verdict(e.Verdicts.DMARC),
			"action": action,
		},
	}
	switch {
	case e.Unused:
		action["type"] = "Lambda"
		action["functionArn"] = "arn:aws:lambda:us-east-1:123456789012:function:f"
		delete(action, "encoding")
	case e.Stored:
		action["type"] = "S3"
		action["bucketName"] = InboundBucket
		action["objectKey"] = InboundPrefix + e.ProviderMessageID
		delete(action, "encoding")
	default:
		obj["content"] = base64.StdEncoding.EncodeToString(e.Message)
	}
	b, err := json.Marshal(obj)
	if err != nil {
		panic(err)
	}
	return string(b)
}
