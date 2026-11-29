// Package inboundcontenttest is the contract test suite of the provider port
// inboundcontent.Fetcher. Each adapter calls Run in its tests with a Harness for
// its provider. The cases are F1 to F7 of the plan.
package inboundcontenttest

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inboundcontent"
)

// Harness connects the suite to a provider.
type Harness struct {
	// Fetcher is the fetcher under test.
	Fetcher inboundcontent.Fetcher
	// Put stores a message in the store of the provider and returns its
	// reference.
	Put func(t *testing.T, data []byte) domain.ContentRef
	// Missing returns a reference that the fetcher permits and that has no
	// message.
	Missing func(t *testing.T) domain.ContentRef
	// Foreign returns references that the fetcher must refuse with no request:
	// a reference of another provider, and each other reference that the
	// provider does not permit.
	Foreign func(t *testing.T) []domain.ContentRef
	// Requests returns the number of requests that the store got up to now.
	Requests func() int
	// Served returns the number of message bytes that the store sent up to now.
	// It can be nil.
	Served func() int64
	// Stop makes the store not available and returns a function that makes it
	// available again.
	Stop func(t *testing.T) (restore func())
}

// Run runs the cases F1 to F7.
func Run(t *testing.T, h Harness) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	t.Run("F1_read_1_MiB", func(t *testing.T) {
		data := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
		ref := h.Put(t, data)
		got, err := h.Fetcher.Fetch(ctx, ref, 2<<20)
		if err != nil {
			t.Fatalf("fetch: %v", err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("the message has %d bytes, want %d and the same bytes", len(got), len(data))
		}
	})

	t.Run("F2_missing_reference", func(t *testing.T) {
		_, err := h.Fetcher.Fetch(ctx, h.Missing(t), 1<<20)
		if !errors.Is(err, inboundcontent.ErrNotFound) {
			t.Fatalf("error = %v, want ErrNotFound", err)
		}
	})

	t.Run("F3_one_byte_over_the_limit", func(t *testing.T) {
		const max = 4096
		ref := h.Put(t, bytes.Repeat([]byte("x"), max+1))
		var before int64
		if h.Served != nil {
			before = h.Served()
		}
		_, err := h.Fetcher.Fetch(ctx, ref, max)
		if !errors.Is(err, inboundcontent.ErrTooLarge) {
			t.Fatalf("error = %v, want ErrTooLarge", err)
		}
		if h.Served != nil {
			if n := h.Served() - before; n > max+1 {
				t.Errorf("the fetcher read %d bytes, want at most %d", n, max+1)
			}
		}
		exact := h.Put(t, bytes.Repeat([]byte("y"), max))
		if got, err := h.Fetcher.Fetch(ctx, exact, max); err != nil || len(got) != max {
			t.Fatalf("a message of exactly maxBytes: %d bytes, error = %v", len(got), err)
		}
	})

	t.Run("F4_reference_that_is_not_permitted", func(t *testing.T) {
		before := h.Requests()
		for _, ref := range h.Foreign(t) {
			_, err := h.Fetcher.Fetch(ctx, ref, 1<<20)
			if !errors.Is(err, inboundcontent.ErrRefused) {
				t.Errorf("reference %+v: error = %v, want ErrRefused", ref, err)
			}
		}
		if n := h.Requests() - before; n != 0 {
			t.Errorf("the fetcher made %d requests for references that it refuses, want 0", n)
		}
	})

	t.Run("F5_store_stopped", func(t *testing.T) {
		ref := h.Put(t, []byte("hello"))
		restore := h.Stop(t)
		defer restore()
		_, err := h.Fetcher.Fetch(ctx, ref, 1<<20)
		if !errors.Is(err, inboundcontent.ErrUnavailable) {
			t.Fatalf("error = %v, want ErrUnavailable", err)
		}
	})

	t.Run("F6_cancelled_context", func(t *testing.T) {
		ref := h.Put(t, []byte("hello"))
		c, stop := context.WithCancel(ctx)
		stop()
		start := time.Now()
		_, err := h.Fetcher.Fetch(c, ref, 1<<20)
		if err == nil {
			t.Fatal("fetch with a cancelled context gave no error")
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("the fetch took %s, want less than 1 second", d)
		}
		if !errors.Is(err, context.Canceled) && !errors.Is(err, inboundcontent.ErrUnavailable) {
			t.Errorf("error = %v, want a context error", err)
		}
	})

	t.Run("F7_error_text_has_a_reason_code_only", func(t *testing.T) {
		missing := h.Missing(t)
		cases := []struct {
			name string
			ref  domain.ContentRef
			max  int64
		}{{"not_found", missing, 1 << 20}}
		for i, ref := range h.Foreign(t) {
			cases = append(cases, struct {
				name string
				ref  domain.ContentRef
				max  int64
			}{"refused_" + string(rune('a'+i)), ref, 1 << 20})
		}
		for _, c := range cases {
			_, err := h.Fetcher.Fetch(ctx, c.ref, c.max)
			if err == nil {
				t.Errorf("%s: no error", c.name)
				continue
			}
			if inboundcontent.Reason(err) == "" {
				t.Errorf("%s: the error has no reason code: %v", c.name, err)
			}
			if c.ref.Location != "" && strings.Contains(err.Error(), c.ref.Location) {
				t.Errorf("%s: the error text has the location: %v", c.name, err)
			}
		}
	})
}
