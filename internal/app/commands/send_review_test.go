package commands_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/techorionai/constellation-email/internal/app/commands"
	"github.com/techorionai/constellation-email/internal/domain"
)

// R3: a retry of an accepted request gets the first result, also after the sender
// rule, the template, or the suppression list changed. The idempotency check
// comes before all other checks.
func TestR3_ReplayBeforeOtherChecks(t *testing.T) {
	ctx := context.Background()
	f := newSendFixture(t)
	in := tpl("welcome", map[string]string{"Name": "A"})
	cmd := commands.SendMessage{Input: in, IdempotencyKey: "k-r3", RequestHash: []byte("h"), Principal: sender}
	first, err := f.send.Execute(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	entries := len(f.audit.Entries())
	delete(f.mem.rules, "r1")
	delete(f.mem.templates, "t1")
	second, err := f.send.Execute(ctx, cmd)
	if err != nil {
		t.Fatalf("retry after the rule and the template changed: %v", err)
	}
	if second.ID != first.ID || f.messages.Count() != 1 {
		t.Fatalf("IDs %s and %s, messages = %d", first.ID, second.ID, f.messages.Count())
	}
	if len(f.audit.Entries()) != entries {
		t.Fatalf("the retry wrote %d audit entries", len(f.audit.Entries())-entries)
	}
	// The same key with another request is refused before the other checks.
	cmd.RequestHash = []byte("other")
	_, err = f.send.Execute(ctx, cmd)
	if status, code := problem(t, err); status != http.StatusUnprocessableEntity || code != commands.CodeIdempotencyKeyReused {
		t.Fatalf("%d %s", status, code)
	}
	// A new key still meets the sender rule.
	cmd.IdempotencyKey = "k-r3-new"
	_, err = f.send.Execute(ctx, cmd)
	if _, code := problem(t, err); code != commands.CodeSenderNotAllowed {
		t.Fatalf("code = %s, want sender_not_allowed", code)
	}
}

// R4: a message that is larger than the limit of the provider after the encoding
// gets 413 at the accept step, and nothing is stored.
func TestR4_MessageLargerThanTheProviderLimit(t *testing.T) {
	ctx := context.Background()
	f := newSendFixture(t)
	in := content()
	// The request limit is 1 MiB for each part. A byte that is not ASCII makes 3
	// bytes in quoted-printable form, so the 2 parts make about 6 MiB.
	big := strings.Repeat("é", 1<<19)
	in.Content.Text, in.Content.HTML = big, &big
	_, err := f.send.Execute(ctx, commands.SendMessage{Input: in, Principal: sender})
	if status, code := problem(t, err); status != http.StatusRequestEntityTooLarge || code != commands.CodeContentTooLarge {
		t.Fatalf("%d %s, want 413 content_too_large", status, code)
	}
	if f.messages.Count() != 0 || len(f.invalid()) != 1 {
		t.Fatalf("messages = %d, invalid entries = %d", f.messages.Count(), len(f.invalid()))
	}
	// A smaller text is accepted.
	in.Content.Text = strings.Repeat("é", 1000)
	if _, err := f.send.Execute(ctx, commands.SendMessage{Input: in, Principal: sender}); err != nil {
		t.Fatal(err)
	}
}

// R2: a header that cannot be written in lines of 998 octets or less gives 422 at
// the accept step.
func TestR2_UnbuildableHeaderGives422(t *testing.T) {
	ctx := context.Background()
	f := newSendFixture(t)
	in := content()
	in.Content.Subject = strings.Repeat("x", 998)
	_, err := f.send.Execute(ctx, commands.SendMessage{Input: in, Principal: sender})
	if status, code := problem(t, err); status != http.StatusUnprocessableEntity || code != domain.CodeValidationFailed {
		t.Fatalf("%d %s, want 422 validation_failed", status, code)
	}
	if f.messages.Count() != 0 {
		t.Fatal("the service stored the message")
	}
}
