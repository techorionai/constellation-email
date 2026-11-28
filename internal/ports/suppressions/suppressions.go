// Package suppressions is the port of the suppression store.
package suppressions

import (
	"context"
	"errors"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
)

// Errors of the store.
var (
	// ErrNotFound means that the suppression does not exist.
	ErrNotFound = errors.New("suppression not found")
	// ErrExists means that the address has a suppression, with no case.
	ErrExists = errors.New("the suppression exists")
	// ErrUnavailable means that the store did not answer.
	ErrUnavailable = errors.New("the store is not available")
)

// Cursor is the position after the last suppression of a page.
type Cursor struct {
	CreatedAt time.Time
	ID        string
}

// Filter limits a list. An empty Reason means all reasons.
type Filter struct {
	Reason string
}

// Repository stores the suppressions. A method that changes data joins the
// transaction in the context.
type Repository interface {
	// Insert adds a suppression. It returns ErrExists if the address has one.
	Insert(ctx context.Context, s domain.Suppression) error
	// Delete removes a suppression and returns it. It returns ErrNotFound if
	// the suppression does not exist.
	Delete(ctx context.Context, id string) (domain.Suppression, error)
	// FindByAddress returns the suppression of an address in lower case, or
	// ErrNotFound.
	FindByAddress(ctx context.Context, addressLower string) (domain.Suppression, error)
	// List returns at most limit suppressions, newest first, after the cursor.
	List(ctx context.Context, f Filter, after *Cursor, limit int) ([]domain.Suppression, error)
	// Unavailable tells whether err means that the store cannot serve requests
	// now.
	Unavailable(err error) bool
}
