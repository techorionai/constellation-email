// Package templates is the port of the template store.
package templates

import (
	"context"
	"errors"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
)

// Errors of the store.
var (
	// ErrNotFound means that the template does not exist.
	ErrNotFound = errors.New("template not found")
	// ErrKeyTaken means that another template has the key.
	ErrKeyTaken = errors.New("the template key is taken")
	// ErrUnavailable means that the store did not answer.
	ErrUnavailable = errors.New("the store is not available")
)

// Cursor is the position after the last template of a page.
type Cursor struct {
	CreatedAt time.Time
	ID        string
}

// Repository stores the templates. A method that changes data joins the
// transaction in the context. The caller starts the transaction and commits it.
type Repository interface {
	// Insert adds a template. It returns ErrKeyTaken if the key is taken.
	Insert(ctx context.Context, t domain.Template) error
	// GetForUpdate returns a template and locks its row in the transaction. It
	// returns ErrNotFound if the template does not exist.
	GetForUpdate(ctx context.Context, id string) (domain.Template, error)
	// Update writes the fields description, subject, text, html, variables,
	// and updated_at of a template.
	Update(ctx context.Context, t domain.Template) error
	// Delete removes a template and returns it. It returns ErrNotFound if the
	// template does not exist.
	Delete(ctx context.Context, id string) (domain.Template, error)
	// Get returns a template, or ErrNotFound.
	Get(ctx context.Context, id string) (domain.Template, error)
	// GetByKey returns the template with the key, or ErrNotFound.
	GetByKey(ctx context.Context, key string) (domain.Template, error)
	// List returns at most limit templates, newest first, after the cursor. A
	// nil cursor starts at the newest template.
	List(ctx context.Context, after *Cursor, limit int) ([]domain.Template, error)
	// Unavailable tells whether err means that the store cannot serve requests
	// now. It covers the errors of the transaction begin and commit.
	Unavailable(err error) bool
}
