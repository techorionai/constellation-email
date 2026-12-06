package errors_test

import (
	stderrors "errors"
	"net/http"
	"strings"
	"testing"

	"github.com/techorionai/constellation-email/internal/common/errors"
)

// TestProblemErrorCause covers Unwrap, WithCause, and errors.As and errors.Is
// through a ProblemError (R2).
func TestProblemErrorCause(t *testing.T) {
	cause := stderrors.New("lock timeout secret-detail")
	p := errors.NewUnavailable()
	if p.Unwrap() != nil || stderrors.Is(p, cause) {
		t.Fatal("a problem with no cause has a cause")
	}
	if got := p.WithCause(cause); got != p || !stderrors.Is(p.Cause, cause) {
		t.Fatal("WithCause does not set the cause on the same problem")
	}
	if !stderrors.Is(p, cause) || !stderrors.Is(p.Unwrap(), cause) {
		t.Fatal("errors.Is does not find the cause")
	}
	wrapped := stderrors.Join(stderrors.New("outer"), p)
	pe, ok := errors.AsProblem(wrapped)
	if !ok || pe != p {
		t.Fatal("AsProblem does not find the problem")
	}
	var target *errors.ProblemError
	if !stderrors.As(p, &target) || target.Status != http.StatusServiceUnavailable {
		t.Fatal("errors.As does not find the problem")
	}
}

// TestProblemErrorCauseNotShown makes sure that the text of the error does not
// have the cause and that the answer fields do not change (R2).
func TestProblemErrorCauseNotShown(t *testing.T) {
	plain := errors.NewUnavailable()
	with := errors.NewUnavailable().WithCause(stderrors.New("secret-detail"))
	if with.Error() != plain.Error() || strings.Contains(with.Error(), "secret-detail") {
		t.Fatalf("Error() = %q, want %q", with.Error(), plain.Error())
	}
	if with.Status != plain.Status || with.Code != plain.Code || with.Detail != plain.Detail || with.RetryAfter != plain.RetryAfter {
		t.Fatal("the answer fields changed with a cause")
	}
}
