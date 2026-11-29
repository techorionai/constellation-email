// Package providernotices is the provider port of the delivery notifications. A
// provider sends a notification to the service. A decoder checks that the
// notification is authentic and maps it to domain delivery events. The domain and
// the application layer know only this port. A provider is an adapter behind it.
// The types of the port are standard types and domain types, so a new provider
// does not change the port (decision D3).
package providernotices

import (
	"context"
	"errors"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
)

// Errors of a decoder. Each error has a fixed reason code for logs only. The
// error has no text of the notification.
var (
	// ErrRefused means that the notification is not authentic.
	ErrRefused = errors.New("the notification is refused")
	// ErrMalformed means that the notification is authentic but the service cannot
	// decode it.
	ErrMalformed = errors.New("the notification is malformed")
	// ErrUnavailable means that the decoder cannot decide now, for example
	// because a network call that it needs failed. The sender can send the
	// notification again.
	ErrUnavailable = errors.New("the decoder is not available")
)

// RefusedError is the error of a notification that a decoder refuses. It has a
// fixed reason code and no other text.
type RefusedError struct {
	Reason string
}

// Error returns the reason code.
func (e *RefusedError) Error() string { return "the notification is refused: " + e.Reason }

// Is makes errors.Is(err, ErrRefused) true.
func (e *RefusedError) Is(target error) bool { return target == ErrRefused }

// MalformedError is the error of a notification that a decoder cannot decode.
type MalformedError struct {
	Reason string
}

// Error returns the reason code.
func (e *MalformedError) Error() string { return "the notification is malformed: " + e.Reason }

// Is makes errors.Is(err, ErrMalformed) true.
func (e *MalformedError) Is(target error) bool { return target == ErrMalformed }

// UnavailableError is the error of a decoder that cannot decide now.
type UnavailableError struct {
	Reason string
}

// Error returns the reason code.
func (e *UnavailableError) Error() string { return "the decoder is not available: " + e.Reason }

// Is makes errors.Is(err, ErrUnavailable) true.
func (e *UnavailableError) Is(target error) bool { return target == ErrUnavailable }

// Unavailable makes the error of a decoder that cannot decide now.
func Unavailable(reason string) error { return &UnavailableError{Reason: reason} }

// Refused makes the error of a notification that is not authentic.
func Refused(reason string) error { return &RefusedError{Reason: reason} }

// Malformed makes the error of a notification that the service cannot decode.
func Malformed(reason string) error { return &MalformedError{Reason: reason} }

// Reason returns the fixed reason code of an error of a decoder, or an empty
// text.
func Reason(err error) string {
	var r *RefusedError
	var m *MalformedError
	var u *UnavailableError
	switch {
	case errors.As(err, &r):
		return r.Reason
	case errors.As(err, &m):
		return m.Reason
	case errors.As(err, &u):
		return u.Reason
	}
	return ""
}

// Raw is a request of a provider. Only the adapter selects and reads the
// headers of the provider.
type Raw struct {
	// Headers has all request headers with canonical names.
	Headers map[string][]string
	// Body is the request body.
	Body []byte
	// ReceivedAt is the time that the service received the request.
	ReceivedAt time.Time
}

// Notification is the result of a decoder.
type Notification struct {
	// Delivery has the delivery events. A notification that the service does not
	// use has none.
	Delivery []domain.DeliveryEvent
	// Inbound has the received messages. A notification that is not about a
	// received message has none.
	Inbound []domain.InboundReceipt
}

// Decoder checks a request of a provider and decodes it. Decode returns
// ErrRefused (also as a wrapped error) for a request that is not authentic, and
// ErrMalformed for a request that is authentic and not readable, and
// ErrUnavailable if a failure that can pass stops the check. A notification
// that the service does not use gives an empty Notification and no error. A
// decoder does not log or return the body, the signature, the certificate, the
// subject, the headers, or the diagnostic text.
type Decoder interface {
	Decode(ctx context.Context, raw Raw) (Notification, error)
}

// PayloadDecoder decodes the payload that an authentic envelope carries. An
// adapter for the envelope, for example a signed transport, checks the
// authenticity and gives the payload to a PayloadDecoder. The id is a value
// from the authenticated part of the envelope.
type PayloadDecoder interface {
	DecodePayload(ctx context.Context, payload []byte, id string, receivedAt time.Time) (Notification, error)
}

// Registry finds the decoder of a provider key. A provider with no notifications
// has no decoder.
type Registry interface {
	Decoder(key string) (Decoder, bool)
}

// Static is a Registry with a fixed set of decoders.
type Static map[string]Decoder

// Decoder returns the decoder of the key.
func (s Static) Decoder(key string) (Decoder, bool) {
	d, ok := s[key]
	return d, ok
}
