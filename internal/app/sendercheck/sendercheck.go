// Package sendercheck applies the sender rules of an app to a sender address. The
// send command uses it when it accepts a message, and the worker uses it again
// before a send (decision D15).
package sendercheck

import (
	"context"
	"fmt"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/senderrules"
)

// pageSize is the number of rules that one call of List reads. One more rule
// than the page shows that a next page exists.
const pageSize = 200

// Allowed tells whether the rules of the app let it send from the address. An app
// with no name is not allowed. The error is the error of the store.
func Allowed(ctx context.Context, repo senderrules.Repository, app, from string) (bool, error) {
	if app == "" {
		return false, nil
	}
	var (
		rules  []domain.SenderRule
		cursor *senderrules.Cursor
	)
	for {
		page, err := repo.List(ctx, senderrules.Filter{App: app}, cursor, pageSize+1)
		if err != nil {
			return false, fmt.Errorf("list the sender rules: %w", err)
		}
		more := len(page) > pageSize
		if more {
			page = page[:pageSize]
		}
		rules = append(rules, page...)
		if !more {
			break
		}
		last := page[len(page)-1]
		cursor = &senderrules.Cursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}
	return domain.SenderAllowed(rules, from), nil
}
