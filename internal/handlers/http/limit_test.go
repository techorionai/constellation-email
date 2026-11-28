package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
)

// R11: a template with a text part and an HTML part of the largest size, where
// each character is a control character, needs 6 bytes of JSON for each
// character. The body limit of the template routes must hold this request.
func TestR11_TemplateBodyLimitHoldsEscapedParts(t *testing.T) {
	part := strings.Repeat("\x01", domain.MaxBodyLength)
	body, err := json.Marshal(map[string]string{"text": part, "html": part})
	if err != nil {
		t.Fatal(err)
	}
	if len(body) <= 8<<20 {
		t.Fatalf("the test body has %d bytes, and it must be larger than 8 MiB", len(body))
	}
	if int64(len(body)) > MaxTemplateBodyBytes {
		t.Fatalf("the body has %d bytes, and the limit is %d", len(body), MaxTemplateBodyBytes)
	}

	var read int
	h := limitBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		read = len(b)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/templates", bytes.NewReader(body)))
	if rec.Code != http.StatusOK || read != len(body) {
		t.Fatalf("status %d, read %d of %d", rec.Code, read, len(body))
	}

	// A route that is not a template write route keeps the smaller limit. This
	// includes a read or a delete of a template, a path with the same text
	// start, and a deeper path (R9).
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/v1/messages"},
		{http.MethodGet, "/v1/templates"},
		{http.MethodDelete, "/v1/templates/0b1f5c1e-6a45-4a5b-8f0e-6d1e0c2b7a11"},
		{http.MethodPost, "/v1/templatesX"},
		{http.MethodPatch, "/v1/templates/"},
		{http.MethodPatch, "/v1/templates/a/b"},
		{http.MethodPost, "/v1/templates/x/preview"},
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), tc.method, tc.path, bytes.NewReader(body)))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s %s gave status %d, want 413", tc.method, tc.path, rec.Code)
		}
	}
	// A PATCH of a template has the larger limit.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodPatch, "/v1/templates/0b1f5c1e-6a45-4a5b-8f0e-6d1e0c2b7a11", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("a template PATCH gave status %d, want 200", rec.Code)
	}
}

func TestR9_IsTemplateWrite(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodPost, "/v1/templates", true},
		{http.MethodPatch, "/v1/templates/abc", true},
		{http.MethodPut, "/v1/templates/abc", true},
		{http.MethodGet, "/v1/templates", false},
		{http.MethodGet, "/v1/templates/abc", false},
		{http.MethodDelete, "/v1/templates/abc", false},
		{http.MethodPost, "/v1/templatesX", false},
		{http.MethodPost, "/v1/templates/", false},
		{http.MethodPatch, "/v1/templates", false},
		{http.MethodPatch, "/v1/templates/", false},
		{http.MethodPatch, "/v1/templates/abc/x", false},
		{http.MethodPost, "/v1/templates/abc", false},
		{http.MethodPost, "/v1/sender-rules", false},
	} {
		if got := isTemplateWrite(tc.method, tc.path); got != tc.want {
			t.Errorf("isTemplateWrite(%s, %s) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

// R2: the server reads at most MaxConcurrentTemplateWrites template write
// requests at the same time. A request that waits for a slot gets a 503 when
// its context ends. A request that is not a template write does not wait.
func TestR2_TemplateWritesAreLimited(t *testing.T) {
	s := New(Deps{})
	release := make(chan struct{})
	var running atomic.Int32
	entered := make(chan struct{}, MaxConcurrentTemplateWrites)
	h := s.limitTemplateWrites(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		running.Add(1)
		entered <- struct{}{}
		<-release
		running.Add(-1)
	}))
	var wg sync.WaitGroup
	for range MaxConcurrentTemplateWrites {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/templates", nil))
		}()
	}
	for range MaxConcurrentTemplateWrites {
		<-entered
	}

	// The next template write waits, and it gets a 503 when its context ends.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *httptest.ResponseRecorder)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPatch, "/v1/templates/abc", nil))
		done <- rec
	}()
	select {
	case <-done:
		t.Fatal("the request did not wait for a slot")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	if rec := <-done; rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
	if n := running.Load(); n != MaxConcurrentTemplateWrites {
		t.Fatalf("%d handlers run, want %d", n, MaxConcurrentTemplateWrites)
	}

	// A read of a template does not need a slot.
	read := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		s.limitTemplateWrites(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
			ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/templates", nil))
		read <- rec.Code
	}()
	select {
	case <-read:
	case <-time.After(2 * time.Second):
		t.Fatal("a read waited for a slot")
	}

	// The slots come back when the requests end.
	close(release)
	wg.Wait()
	if len(s.templateSlots) != 0 {
		t.Fatalf("%d slots are still taken", len(s.templateSlots))
	}
}
