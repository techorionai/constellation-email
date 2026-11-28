package postgres

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/techorionai/constellation-email/internal/ports/templates"
)

// The error classes: the error classes 08 and 53 and the codes 57P01 to 57P03 mean that the
// store is not available. Another code is a failure of the service.
func TestWrapUnavailableCodes(t *testing.T) {
	cases := map[string]bool{
		"08000": true, "08006": true, "08001": true,
		"53000": true, "53200": true, "53300": true,
		"57P01": true, "57P02": true, "57P03": true,
		"23505": false, "42P01": false, "22P02": false, "57014": false,
	}
	for code, unavailable := range cases {
		err := wrap("op", templates.ErrUnavailable, &pgconn.PgError{Code: code})
		if got := errors.Is(err, templates.ErrUnavailable); got != unavailable {
			t.Errorf("code %s: unavailable = %v, want %v", code, got, unavailable)
		}
	}
	for name, err := range map[string]error{
		"closed network": net.ErrClosed, "end of stream": io.ErrUnexpectedEOF,
		"timeout": context.DeadlineExceeded, "connect": &pgconn.ConnectError{}, "driver closed the connection": pgconn.ErrConnClosed,
	} {
		if !errors.Is(wrap("op", templates.ErrUnavailable, err), templates.ErrUnavailable) || !(&Templates{}).Unavailable(err) {
			t.Errorf("%s must be unavailable", name)
		}
	}
	// A canceled context: an error that is not a failure of the connection is not unavailable.
	for name, err := range map[string]error{
		"canceled": context.Canceled, "scan": errors.New("scan: wrong type"),
	} {
		if errors.Is(wrap("op", templates.ErrUnavailable, err), templates.ErrUnavailable) || (&Templates{}).Unavailable(err) {
			t.Errorf("%s must not be unavailable", name)
		}
	}
}

func TestViolates(t *testing.T) {
	if !violates(&pgconn.PgError{Code: "23505", ConstraintName: templateKeyIndex}, templateKeyIndex) {
		t.Fatal("the violation of the key index is a taken key")
	}
	for name, err := range map[string]error{
		"another index": &pgconn.PgError{Code: "23505", ConstraintName: "templates_pkey"},
		"another code":  &pgconn.PgError{Code: "23502", ConstraintName: templateKeyIndex},
		"plain error":   errors.New("x"),
	} {
		if violates(err, templateKeyIndex) {
			t.Errorf("%s is not a taken key", name)
		}
	}
}
