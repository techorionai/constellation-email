// Package mailsender is the provider port of the send path. The domain and the
// application layer know only this port. A provider is an adapter behind it.
// The types of the port are standard types and domain types, so a new provider
// does not change the port.
package mailsender

import (
	"context"

	"github.com/techorionai/constellation-email/internal/domain"
)

// OutboundMessage is a message for a provider. Raw is the RFC 5322 message that
// domain.BuildMessage makes. The envelope has the sender and the recipients. A
// bcc recipient is in the envelope and not in Raw.
type OutboundMessage struct {
	MessageID  domain.MessageID
	From       domain.Address
	Recipients []domain.Address
	Raw        []byte
}

// Capabilities are the limits and the features of a provider. They are known
// with no connection.
type Capabilities struct {
	// DeliveryNotifications is true if the provider sends delivery notifications.
	DeliveryNotifications bool
	// MaxRecipients is the largest number of envelope recipients of one send.
	MaxRecipients int
	// MaxMessageBytes is the largest size of Raw.
	MaxMessageBytes int
}

// Sender sends a message with a provider.
type Sender interface {
	// Send gives the message to the provider. A provider that accepts the message,
	// also for only some recipients, gives a result and no error. The result has
	// the recipients that the provider rejected. An error is a *domain.SendError,
	// or an error of the context. No other error type and no text of the provider
	// leaves an adapter.
	Send(ctx context.Context, msg OutboundMessage) (domain.SendResult, error)
	// Capabilities returns the limits and the features of the provider.
	Capabilities() Capabilities
}
