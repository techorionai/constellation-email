// Package senderrules is the port of the sender rule store.
package senderrules

import (
	"context"
	"errors"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
)

// Errors of the store.
var (
	// ErrNotFound means that the rule does not exist.
	ErrNotFound = errors.New("sender rule not found")
	// ErrExists means that the rule exists for the app, the kind, and the value.
	ErrExists = errors.New("the sender rule exists")
	// ErrUnavailable means that the store did not answer.
	ErrUnavailable = errors.New("the store is not available")
)

// Cursor is the position after the last rule of a page.
type Cursor struct {
	CreatedAt time.Time
	ID        string
}

// Filter limits a list. An empty App means all apps.
type Filter struct {
	App string
}

// Repository stores the sender rules. A method that changes data joins the
// transaction in the context.
type Repository interface {
	// Insert adds a rule. It returns ErrExists if the rule exists.
	Insert(ctx context.Context, r domain.SenderRule) error
	// Delete removes a rule and returns it. It returns ErrNotFound if the rule
	// does not exist.
	Delete(ctx context.Context, id string) (domain.SenderRule, error)
	// List returns at most limit rules, newest first, after the cursor.
	List(ctx context.Context, f Filter, after *Cursor, limit int) ([]domain.SenderRule, error)
	// Unavailable tells whether err means that the store cannot serve requests
	// now.
	Unavailable(err error) bool
}
