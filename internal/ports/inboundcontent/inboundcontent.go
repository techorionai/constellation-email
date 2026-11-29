// Package inboundcontent is the provider port of the content store. A provider
// can keep the message of a large inbound notice. The Fetcher reads it. The
// domain and the application layer know only this port. A provider is an
// adapter behind it. The types of the port are standard types and domain types.
package inboundcontent

import (
	"context"
	"errors"

	"github.com/techorionai/constellation-email/internal/domain"
)

// Errors of a fetcher. Each error has a fixed reason code for logs only. The
// error has no key, no bucket, and no text of the provider.
var (
	// ErrNotFound means that the store has no message at the reference.
	ErrNotFound = errors.New("the content does not exist")
	// ErrTooLarge means that the message is larger than the limit.
	ErrTooLarge = errors.New("the content is too large")
	// ErrRefused means that the reference is not permitted. The fetcher made no
	// request.
	ErrRefused = errors.New("the content reference is refused")
	// ErrUnavailable means that the fetcher cannot read the content now. The
	// caller can try again.
	ErrUnavailable = errors.New("the content store is not available")
)

// Error is an error of a fetcher with a fixed reason code.
type Error struct {
	kind   error
	Reason string
}

// Error returns the kind and the reason code.
func (e *Error) Error() string { return e.kind.Error() + ": " + e.Reason }

// Is makes errors.Is(err, ErrNotFound) and the 3 other kinds work.
func (e *Error) Is(target error) bool { return target == e.kind }

// NotFound makes an ErrNotFound error with a reason code.
func NotFound(reason string) error { return &Error{kind: ErrNotFound, Reason: reason} }

// TooLarge makes an ErrTooLarge error with a reason code.
func TooLarge(reason string) error { return &Error{kind: ErrTooLarge, Reason: reason} }

// Refused makes an ErrRefused error with a reason code.
func Refused(reason string) error { return &Error{kind: ErrRefused, Reason: reason} }

// Unavailable makes an ErrUnavailable error with a reason code.
func Unavailable(reason string) error { return &Error{kind: ErrUnavailable, Reason: reason} }

// Reason returns the fixed reason code of an error of a fetcher, or an empty
// text.
func Reason(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}

// Fetcher reads the message that a provider stored.
type Fetcher interface {
	// Fetch returns the message at the reference. It reads a maximum of
	// maxBytes plus 1 byte. It returns ErrTooLarge if the message is larger than
	// maxBytes. It returns ErrRefused with no request if the reference is not a
	// reference that the fetcher permits. It does not delete the message.
	Fetch(ctx context.Context, ref domain.ContentRef, maxBytes int64) ([]byte, error)
}
