// Package sesnotify decodes the JSON notifications of AWS SES to domain delivery
// events. It implements providernotices.PayloadDecoder. SES has two forms: the
// identity notifications (the field notificationType) and the event publishing
// with a configuration set (the field eventType). Both give the same events. The
// package reads the payload that an authentic SNS envelope carries. It does no
// check of authenticity. It imports the standard library, the domain, and the
// port only. No SES text and no subject leave the package (decision D17).
package sesnotify

import (
	"context"
	"encoding/json"
	"net/mail"
	"strings"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
)

// Provider is the name of the provider in the reference of a delivery event. It
// is the name that the SES send adapter writes in its send result.
const Provider = "ses"

// Decoder decodes the JSON of an SES notification.
type Decoder struct {
	bucket string
	prefix string
	// inboundOff is true when the service has inbound email turned off.
	inboundOff bool
}

var _ providernotices.PayloadDecoder = Decoder{}

// Option changes the decoder.
type Option func(*Decoder)

// WithInbound sets the store location that the decoder permits for a received
// message that SES stored. The bucket must be the bucket of the notice. The object
// key must start with the prefix. An empty bucket means that the decoder refuses
// each notice with a stored message.
func WithInbound(bucket, prefix string) Option {
	return func(d *Decoder) { d.bucket, d.prefix = bucket, prefix }
}

// WithInboundEnabled tells the decoder whether the service has inbound email
// turned on. With false, a notice with a stored message gives no receipt and no
// error, as with any other action that the service does not use. The default is
// true.
func WithInboundEnabled(enabled bool) Option {
	return func(d *Decoder) { d.inboundOff = !enabled }
}

// New makes a decoder.
func New(opts ...Option) Decoder {
	d := Decoder{}
	for _, o := range opts {
		o(&d)
	}
	return d
}

// message has the fields of the SES notification that the service reads. It has
// no subject, no header, and no diagnostic text.
type message struct {
	NotificationType string `json:"notificationType"`
	EventType        string `json:"eventType"`
	Mail             struct {
		MessageID string `json:"messageId"`
	} `json:"mail"`
	Delivery *struct {
		Timestamp  string   `json:"timestamp"`
		Recipients []string `json:"recipients"`
	} `json:"delivery"`
	Bounce *struct {
		BounceType        string `json:"bounceType"`
		Timestamp         string `json:"timestamp"`
		BouncedRecipients []struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"bouncedRecipients"`
	} `json:"bounce"`
	Complaint *struct {
		Timestamp           string `json:"timestamp"`
		ComplainedRecipient []struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"complainedRecipients"`
	} `json:"complaint"`
	Receipt *receipt `json:"receipt"`
	Content string   `json:"content"`
}

// DecodePayload decodes the JSON of an SES notification. A kind that the service
// does not use, for example Open or Click, gives no event and no error.
func (d Decoder) DecodePayload(_ context.Context, payload []byte, id string, receivedAt time.Time) (providernotices.Notification, error) {
	var m message
	if err := json.Unmarshal(payload, &m); err != nil {
		return providernotices.Notification{}, providernotices.Malformed("ses_json")
	}
	kind := m.NotificationType
	if kind == "" {
		kind = m.EventType
	}
	ev := domain.DeliveryEvent{
		ProviderRef: domain.ProviderRef{Provider: Provider, ID: m.Mail.MessageID}, NotificationID: id, At: receivedAt,
	}
	var stamp string
	var recipients []string
	switch kind {
	case "Received":
		return d.decodeReceived(m, id, receivedAt)
	case "Delivery":
		if m.Delivery == nil {
			return providernotices.Notification{}, providernotices.Malformed("ses_delivery")
		}
		ev.Kind, stamp, recipients = domain.DeliveryDelivered, m.Delivery.Timestamp, m.Delivery.Recipients
	case "Bounce":
		if m.Bounce == nil {
			return providernotices.Notification{}, providernotices.Malformed("ses_bounce")
		}
		ev.Kind, stamp, ev.BounceType = domain.DeliveryBounced, m.Bounce.Timestamp, bounceType(m.Bounce.BounceType)
		for _, r := range m.Bounce.BouncedRecipients {
			recipients = append(recipients, r.EmailAddress)
		}
	case "Complaint":
		if m.Complaint == nil {
			return providernotices.Notification{}, providernotices.Malformed("ses_complaint")
		}
		ev.Kind, stamp = domain.DeliveryComplained, m.Complaint.Timestamp
		for _, r := range m.Complaint.ComplainedRecipient {
			recipients = append(recipients, r.EmailAddress)
		}
	default:
		return providernotices.Notification{}, nil
	}
	if m.Mail.MessageID == "" || id == "" {
		return providernotices.Notification{}, providernotices.Malformed("ses_message_id")
	}
	for _, r := range recipients {
		if a := address(r); a != "" {
			ev.Recipients = append(ev.Recipients, domain.Address(a))
		}
	}
	if len(ev.Recipients) == 0 {
		return providernotices.Notification{}, providernotices.Malformed("ses_recipients")
	}
	if t, err := time.Parse(time.RFC3339, stamp); err == nil {
		ev.At = t.UTC()
	}
	return providernotices.Notification{Delivery: []domain.DeliveryEvent{ev}}, nil
}

// bounceType maps the SES bounce type to the domain bounce type. A value that
// SES does not define gives undetermined.
func bounceType(s string) string {
	switch strings.ToLower(s) {
	case "permanent":
		return domain.BouncePermanent
	case "transient":
		return domain.BounceTransient
	default:
		return domain.BounceUndetermined
	}
}

// address returns the plain address of a recipient value. SES gives a plain
// address, but a value with a display name still gives the address.
func address(s string) string {
	s = strings.TrimSpace(s)
	if a, err := mail.ParseAddress(s); err == nil {
		return a.Address
	}
	return ""
}
