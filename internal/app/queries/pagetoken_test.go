package queries

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/suppressions"
	"github.com/techorionai/constellation-email/internal/ports/templates"
)

var pos = position{
	CreatedAt: time.Date(2026, 11, 28, 10, 0, 0, 123456000, time.UTC),
	ID:        "0192f2c4-7b1e-7c3a-9d4e-5a6b7c8d9e0f",
}

// U14: the page token. A valid round trip. A token of 513 characters. A token
// with a changed byte. A token of another operation. A token with other filters.
func TestU14_PageToken(t *testing.T) {
	token := encodePageToken(OpTemplatesList, filters{}, pos)
	got, err := decodePageToken(OpTemplatesList, filters{}, token)
	if err != nil || !got.CreatedAt.Equal(pos.CreatedAt) || got.ID != pos.ID {
		t.Fatalf("position = %+v, error = %v", got, err)
	}

	// A token of 513 characters is refused before the decode. The same text
	// with a valid prefix cannot be a valid token, so the length is the check.
	long := token + strings.Repeat("A", MaxPageTokenLength+1-len(token))
	if len(long) != 513 {
		t.Fatalf("test data: length %d", len(long))
	}
	if _, err := decodePageToken(OpTemplatesList, filters{}, long); err == nil {
		t.Error("a token of 513 characters must not be valid")
	}

	changed := []byte(token)
	if changed[10] == 'A' {
		changed[10] = 'B'
	} else {
		changed[10] = 'A'
	}
	if _, err := decodePageToken(OpTemplatesList, filters{}, string(changed)); err == nil {
		t.Error("a token with a changed byte must not be valid")
	}
	if _, err := decodePageToken(OpSuppressionsList, filters{}, token); err == nil {
		t.Error("a Templates_list token on Suppressions_list must not be valid")
	}
	reasonToken := encodePageToken(OpSuppressionsList, filters{Reason: "bounce"}, pos)
	if _, err := decodePageToken(OpSuppressionsList, filters{Reason: "complaint"}, reasonToken); err == nil {
		t.Error("a token with another reason filter must not be valid")
	}
	if _, err := decodePageToken(OpSuppressionsList, filters{}, reasonToken); err == nil {
		t.Error("a token with a filter must not work with no filter")
	}
	appToken := encodePageToken(OpSenderRulesList, filters{App: "helpdesk"}, pos)
	if _, err := decodePageToken(OpSenderRulesList, filters{App: "helpdesk"}, appToken); err != nil {
		t.Errorf("the same app filter: %v", err)
	}
	if _, err := decodePageToken(OpSenderRulesList, filters{App: "other"}, appToken); err == nil {
		t.Error("a token with another app filter must not be valid")
	}
	for name, bad := range map[string]string{
		"bad ID":   encodePageToken(OpTemplatesList, filters{}, position{CreatedAt: pos.CreatedAt, ID: "not-a-uuid"}),
		"upper ID": encodePageToken(OpTemplatesList, filters{}, position{CreatedAt: pos.CreatedAt, ID: "0192F2C4-7B1E-7C3A-9D4E-5A6B7C8D9E0F"}),
		"empty":    "",
		"not text": "!!!",
	} {
		if _, err := decodePageToken(OpTemplatesList, filters{}, bad); err == nil {
			t.Errorf("%s: the token must not be valid", name)
		}
	}
}

type failingTemplates struct{ templates.Repository }

func (failingTemplates) List(context.Context, *templates.Cursor, int) ([]domain.Template, error) {
	return nil, errors.New("the store must not be called")
}

// The handler returns the 400 error for a token of 513 characters before it
// calls the store.
func TestListRefusesLongTokenBeforeStore(t *testing.T) {
	h := NewListTemplates(failingTemplates{})
	_, err := h.Execute(context.Background(), ListTemplates{PageToken: strings.Repeat("A", 513)})
	pe, ok := apperrors.AsProblem(err)
	if !ok || pe.Code != CodeInvalidPageToken || pe.Status != 400 {
		t.Fatalf("error = %v", err)
	}
	size := 0
	if _, err := h.Execute(context.Background(), ListTemplates{PageSize: &size}); err == nil {
		t.Fatal("a page size of 0 must give an error")
	} else if pe, _ := apperrors.AsProblem(err); pe.Code != CodeInvalidParameter {
		t.Fatalf("error = %v", err)
	}
}

type fakeSuppressions struct {
	suppressions.Repository
	found domain.Suppression
	err   error
}

func (f fakeSuppressions) FindByAddress(_ context.Context, key string) (domain.Suppression, error) {
	if key != "a@example.com" {
		return domain.Suppression{}, suppressions.ErrNotFound
	}
	return f.found, f.err
}

// The lookup changes the address to lower case, and its errors have no address.
func TestLookupSuppression(t *testing.T) {
	h := NewLookupSuppression(fakeSuppressions{found: domain.Suppression{ID: "x", Address: "A@Example.com"}})
	got, err := h.Execute(context.Background(), LookupSuppression{Address: "a@EXAMPLE.com"})
	if err != nil || got.ID != "x" {
		t.Fatalf("suppression = %+v, error = %v", got, err)
	}
	for _, addr := range []string{"b@example.com", "not an address <x@y.example>", "bad"} {
		_, err := h.Execute(context.Background(), LookupSuppression{Address: addr})
		pe, ok := apperrors.AsProblem(err)
		if !ok || strings.Contains(pe.Detail, "example") || strings.Contains(pe.Detail, "bad") {
			t.Errorf("address %q: error = %v", addr, err)
		}
	}
}
