// Package messages is the port of the message store.
package messages

import (
	"context"
	"errors"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
)

// Errors of the store.
var (
	// ErrNotFound means that the message does not exist.
	ErrNotFound = errors.New("message not found")
	// ErrBusy means that another instance has the lock of the message.
	ErrBusy = errors.New("the message is locked by another instance")
	// ErrStale means that WriteResult did not write, because the message is
	// final or another attempt has the message now. A late result of an attempt
	// whose lease ended gets this error.
	ErrStale = errors.New("the message changed since the claim")
	// ErrUnavailable means that the store did not answer.
	ErrUnavailable = errors.New("the store is not available")
)

// Cursor is the position after the last message of a page.
type Cursor struct {
	CreatedAt time.Time
	ID        domain.MessageID
}

// Filter limits a list. An empty App means all apps. A nil time or an empty
// status means no limit.
type Filter struct {
	App         string
	State       domain.MessageState
	CreatedFrom *time.Time
	CreatedTo   *time.Time
}

// Pending is a message that still needs a send. The reconcile job reads it.
type Pending struct {
	ID  domain.MessageID
	Due time.Time
}

// Store keeps the messages and their recipients. A method that changes data joins
// the transaction in the context. The caller starts the transaction and commits
// it.
type Store interface {
	// Insert adds a message with its recipients.
	Insert(ctx context.Context, m domain.Message) error
	// LockForSend returns a message and its recipients, and locks the row until
	// the end of the transaction. It returns ErrNotFound if the message does not
	// exist, and ErrBusy if another transaction has the lock.
	LockForSend(ctx context.Context, id domain.MessageID) (domain.Message, error)
	// WriteResult writes the new state of the message and of its recipients, the
	// new suppressions, the events, and the audit entries of the outcome. It joins
	// the transaction in the context, or it makes one. It writes only if the
	// stored message is queued or sending and has the attempt number of the
	// outcome (or the number before it, for the claim that starts an attempt).
	// Otherwise it returns ErrStale, or ErrNotFound if the message does not exist.
	WriteResult(ctx context.Context, o domain.SendOutcome) error
	// Get returns a message with its recipients, or ErrNotFound.
	Get(ctx context.Context, id domain.MessageID) (domain.Message, error)
	// List returns at most limit messages, newest first, after the cursor.
	List(ctx context.Context, f Filter, after *Cursor, limit int) ([]domain.Message, error)
	// Pending returns at most limit messages in the state queued or sending, with
	// an ID after the given ID, in the order of the ID.
	Pending(ctx context.Context, after domain.MessageID, limit int) ([]Pending, error)
	// DeleteBefore deletes at most limit messages with a send time before t, with
	// their recipients. It does not delete a message in the state queued or
	// sending. It returns the IDs of the deleted messages.
	DeleteBefore(ctx context.Context, t time.Time, limit int) ([]domain.MessageID, error)
	// Unavailable tells whether err means that the store cannot serve requests.
	Unavailable(err error) bool
}
