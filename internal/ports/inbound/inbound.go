// Package inbound is the port of the store of the inbound messages. The command
// of a notice, the processor, and the read queries use it. A method joins the
// transaction in the context. The caller starts the transaction and commits it.
package inbound

import (
	"context"
	"errors"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
)

// Errors of the store.
var (
	// ErrNotFound means that no visible message has the ID. A message is visible
	// only if its state is available.
	ErrNotFound = errors.New("inbound message not found")
	// ErrNoWork means that no row is due for the processor.
	ErrNoWork = errors.New("no inbound message is due")
	// ErrUnavailable means that the store did not answer.
	ErrUnavailable = errors.New("the store is not available")
)

// New is a received message that the command stores with the state pending.
type New struct {
	// ID is the ID of the inbound message.
	ID      string
	Receipt domain.InboundReceipt
	// Now is the time of the insert. The row is due at this time.
	Now time.Time
}

// Claim is a row that the processor took. The row stays pending until the
// processor stores the result or the failure.
type Claim struct {
	ID                string
	Provider          string
	ProviderMessageID string
	// Attempts is the number of the attempt, with this claim. A store call with
	// another value of Attempts changes nothing (a fencing token).
	Attempts   int
	ReceivedAt time.Time
	// Raw is the message of an inline notice. It is nil for a stored message.
	Raw []byte
	// Ref is the reference of a stored message. It is nil for an inline message.
	Ref        *domain.ContentRef
	Verdicts   domain.Verdicts
	Recipients []domain.Address
}

// Result is the parsed form that the processor stores.
type Result struct {
	// Raw is the raw message.
	Raw     []byte
	Message domain.InboundMessage
}

// Message is a stored message with the state available. It has no raw bytes.
type Message struct {
	ID         string
	ReceivedAt time.Time
	SizeBytes  int64
	Recipients []domain.Address
	Verdicts   domain.Verdicts
	Parsed     domain.InboundMessage
}

// Summary is an item of the list.
type Summary struct {
	ID              string
	ReceivedAt      time.Time
	SizeBytes       int64
	RecipientCount  int
	AttachmentCount int
	IsReply         bool
	AutoSubmitted   bool
	Verdicts        domain.Verdicts
}

// Filter limits the list. A nil time means no limit. From is included and To is
// not included.
type Filter struct {
	From *time.Time
	To   *time.Time
}

// Cursor is the position after the last item of a page.
type Cursor struct {
	ReceivedAt time.Time
	ID         string
}

// Store keeps the inbound messages.
type Store interface {
	// Insert stores the message with the state pending. It returns false and
	// changes nothing if the store has a message with the same provider and
	// provider message ID.
	Insert(ctx context.Context, n New) (bool, error)
	// Claim takes one pending row that is due at now. It adds 1 to the attempts
	// and moves the next attempt to now plus lease. It returns ErrNoWork if no
	// row is due. Two callers never get the same row. A due row that has maxAttempts
	// attempts or more gets the state failed with the code fetch_failed and no raw
	// bytes, and the call takes the next due row. So a message that stops the
	// process in each attempt does not come back with no limit. A maxAttempts of 0
	// or less means no limit.
	Claim(ctx context.Context, now time.Time, lease time.Duration, maxAttempts int) (Claim, error)
	// Store sets the state available and writes the parsed form. It changes the
	// row only if the state is pending and the attempts of the row are the
	// attempts of the claim. It returns false if it changed no row.
	Store(ctx context.Context, c Claim, r Result, now time.Time) (bool, error)
	// Fail sets the state failed with the failure code and deletes the raw bytes.
	// It has the same condition as Store.
	Fail(ctx context.Context, c Claim, code string, now time.Time) (bool, error)
	// Defer moves the next attempt of the claimed row to at. It has the same
	// condition as Store.
	Defer(ctx context.Context, c Claim, at time.Time) (bool, error)
	// Get returns a message with the state available.
	Get(ctx context.Context, id string) (Message, error)
	// Raw returns the raw bytes of a message with the state available.
	Raw(ctx context.Context, id string) ([]byte, error)
	// List returns messages with the state available, by received time
	// descending and then by ID descending, after the cursor.
	List(ctx context.Context, f Filter, after *Cursor, limit int) ([]Summary, error)
	// Unavailable tells whether err means that the store cannot serve requests.
	Unavailable(err error) bool
}
