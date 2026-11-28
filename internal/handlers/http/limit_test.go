package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

	// A route that is not a template route keeps the smaller limit.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/messages", bytes.NewReader(body)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a message route gave status %d, want 413", rec.Code)
	}
}
