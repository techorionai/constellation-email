// Package deliveries is the port of the store that the delivery notifications
// of a provider use. A method joins the transaction in the context. The caller
// starts the transaction and commits it.
package deliveries

import (
	"context"
	"errors"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
)

// Errors of the store.
var (
	// ErrNotFound means that no message has the provider reference.
	ErrNotFound = errors.New("message not found")
	// ErrUnavailable means that the store did not answer.
	ErrUnavailable = errors.New("the store is not available")
)

// Store keeps the IDs of the received notifications and applies the delivery
// events to the messages.
type Store interface {
	// Record keeps the ID of a notification of a provider. It returns false if
	// the store has the ID already.
	Record(ctx context.Context, provider, notificationID string, receivedAt time.Time) (bool, error)
	// LockMessage returns the message with the provider reference and its
	// recipients, and locks the row until the end of the transaction. It returns
	// ErrNotFound if no message has the reference.
	LockMessage(ctx context.Context, ref domain.ProviderRef) (domain.Message, error)
	// WriteRecipients writes the state and the bounce type of each recipient of
	// the message. It does not change the state of the message.
	WriteRecipients(ctx context.Context, m domain.Message) error
	// AddSuppression adds a suppression if the address has none. It returns true
	// if it added the suppression.
	AddSuppression(ctx context.Context, s domain.Suppression) (bool, error)
	// Unavailable tells whether err means that the store cannot serve requests.
	Unavailable(err error) bool
}
