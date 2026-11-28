// Package idempotency is the port of the store of idempotency keys.
package idempotency

import (
	"context"
	"errors"

	"github.com/techorionai/constellation-email/internal/domain"
)

// ErrUnavailable means that the store did not answer.
var ErrUnavailable = errors.New("the store is not available")

// Result is the result of Insert.
type Result string

// The results of Insert.
const (
	// Inserted means that the key is new. It belongs to the message.
	Inserted Result = "inserted"
	// SameRequest means that the key exists with the same request hash. The
	// first message ID is in the result.
	SameRequest Result = "same_request"
	// OtherRequest means that the key exists with another request hash.
	OtherRequest Result = "other_request"
	// InProgress means that the first request with the key did not finish.
	InProgress Result = "in_progress"
	// NotFound is the result of Lookup for a key that the store does not have.
	NotFound Result = "not_found"
)

// Key is the key of a request: the app of the caller and the text of the header.
type Key struct {
	App string
	Key string
}

// Store keeps the idempotency keys.
type Store interface {
	// Insert adds the key with the hash of the request and the message ID. It
	// joins the transaction in the context. If the key exists, it returns the
	// message ID of the first request. If the first request did not commit in a
	// short time, it returns InProgress.
	Insert(ctx context.Context, k Key, hash []byte, id domain.MessageID) (Result, domain.MessageID, error)
	// Lookup reads the key and compares the hash of the request. It returns
	// SameRequest or OtherRequest with the message ID of the first request, or
	// NotFound. It writes nothing and does not wait for a transaction that did
	// not commit. The send command uses it before all other checks, so that a
	// retry of an accepted request gets the first result.
	Lookup(ctx context.Context, k Key, hash []byte) (Result, domain.MessageID, error)
	// Unavailable tells whether err means that the store cannot serve requests.
	Unavailable(err error) bool
}
