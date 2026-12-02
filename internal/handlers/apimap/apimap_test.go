package apimap_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/handlers/apimap"
)

func message(header string, sentAt *time.Time) domain.Message {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return domain.Message{
		ID: "0198a1b2-0000-7000-8000-000000000001", SenderApp: "helpdesk", State: domain.StateSent,
		From: "noreply@example.test", CreatedAt: now, UpdatedAt: now, SendAt: now, SentAt: sentAt,
		MessageIDHeader: header,
		Recipients:      []domain.Recipient{{Address: "a@example.test", Kind: domain.KindTo, State: domain.RecipientSent}},
	}
}

func hasKey(t *testing.T, v any) bool {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	_, ok := m["messageIdHeader"]
	return ok
}

// U3: a stored header and a sent time give the field with the same value.
func TestU3_HeaderAfterAcceptance(t *testing.T) {
	sent := time.Date(2026, 12, 1, 10, 0, 1, 0, time.UTC)
	out, err := apimap.Message(message("<a@email.amazonses.com>", &sent))
	if err != nil {
		t.Fatal(err)
	}
	if out.MessageIdHeader == nil || *out.MessageIdHeader != "<a@email.amazonses.com>" || !hasKey(t, out) {
		t.Fatalf("MessageIdHeader = %v", out.MessageIdHeader)
	}
}

// U4: an empty header gives no field.
func TestU4_NoHeader(t *testing.T) {
	sent := time.Date(2026, 12, 1, 10, 0, 1, 0, time.UTC)
	out, err := apimap.Message(message("", &sent))
	if err != nil {
		t.Fatal(err)
	}
	if out.MessageIdHeader != nil || hasKey(t, out) {
		t.Fatalf("MessageIdHeader = %v", out.MessageIdHeader)
	}
}

// U5: a stored header and no sent time give no field.
func TestU5_NoHeaderWithoutAcceptance(t *testing.T) {
	out, err := apimap.Message(message("<a@example.com>", nil))
	if err != nil {
		t.Fatal(err)
	}
	if out.MessageIdHeader != nil || hasKey(t, out) {
		t.Fatalf("MessageIdHeader = %v", out.MessageIdHeader)
	}
}
