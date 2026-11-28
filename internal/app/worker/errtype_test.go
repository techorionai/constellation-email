package worker

import (
	"errors"
	"fmt"
	"io"
	"testing"
)

// R5: errType gives the type of the cause for an error with 1 or 2 %w verbs.
func TestR5_ErrType(t *testing.T) {
	cause := &causeError{}
	sentinel := errors.New("sentinel")
	for name, err := range map[string]error{
		"one wrap":   fmt.Errorf("op: %w", cause),
		"two wraps":  fmt.Errorf("op: %w: %w", sentinel, cause),
		"two levels": fmt.Errorf("outer: %w", fmt.Errorf("op: %w: %w", sentinel, cause)),
		"join":       errors.Join(sentinel, cause),
	} {
		if got := errType(err); got != "*worker.causeError" {
			t.Errorf("%s: errType = %q", name, got)
		}
	}
	if got := errType(io.EOF); got != "*errors.errorString" {
		t.Errorf("a plain error: %q", got)
	}
}

type causeError struct{}

func (*causeError) Error() string { return "text with an address a@example.test" }
