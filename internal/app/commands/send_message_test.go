package commands_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/auth"
	platformmock "github.com/techorionai/constellation-platform-go/resources/test/mock"

	memadapter "github.com/techorionai/constellation-email/internal/adapters/memory"
	"github.com/techorionai/constellation-email/internal/app/commands"
	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/idempotency"
)

// testMaxMessageBytes is the size limit of the test provider. It is the
// minimum limit of the service (decision D27).
const testMaxMessageBytes = 4 << 20

var sender = auth.Principal{ID: "helpdesk-svc", Type: auth.PrincipalService, App: "helpdesk"}

type sendFixture struct {
	mem      *memory
	messages *memadapter.Messages
	queue    *memadapter.Queue
	idem     *memadapter.Idempotency
	tx       *platformmock.Transactor
	audit    *platformmock.AuditWriter
	events   *platformmock.OutboxWriter
	send     *commands.SendMessageHandler
}

func newSendFixture(t *testing.T) *sendFixture {
	t.Helper()
	f := &sendFixture{
		mem: newMemory(), messages: memadapter.NewMessages(), queue: memadapter.NewQueue(), idem: memadapter.NewIdempotency(),
		tx: &platformmock.Transactor{}, audit: &platformmock.AuditWriter{}, events: &platformmock.OutboxWriter{},
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := func() time.Time { return time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC) }
	refusals, err := commands.NewRefusals(commands.RefusalsDeps{
		Tx: f.tx, Writer: f.audit, Limiter: commands.NewRefusedLimiter(1000, nil), Log: log, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	base := commands.Base{Tx: f.tx, Audit: f.audit, Refusals: refusals, Log: log, Now: now}
	f.send, err = commands.NewSendMessage(commands.SendMessageDeps{
		Base: base, Messages: f.messages, Idempotency: f.idem, Templates: tplRepo{f.mem}, Rules: ruleRepo{f.mem},
		Suppressions: supRepo{f.mem}, Queue: f.queue, Events: f.events, MaxMessageBytes: testMaxMessageBytes,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.mem.rules["r1"] = domain.SenderRule{ID: "r1", App: "helpdesk", Kind: domain.KindDomain, Value: "example.test"}
	f.mem.templates["t1"] = domain.Template{
		ID: "t1", Key: "welcome", Subject: "Hello {{.Name}}", Text: "Hi {{.Name}}. {{.Note}}",
		Variables: []domain.Variable{{Name: "Name", Required: true}, {Name: "Note"}},
	}
	f.mem.templates["t2"] = domain.Template{
		ID: "t2", Key: "big", Subject: "Big", Text: strings.Repeat("{{.Note}}", 200), Variables: []domain.Variable{{Name: "Note"}},
	}
	f.mem.templates["t3"] = domain.Template{
		ID: "t3", Key: "subject", Subject: "{{.Name}}", Text: "x", Variables: []domain.Variable{{Name: "Name", Required: true}},
	}
	return f
}

func content(to ...string) domain.NewMessageInput {
	if len(to) == 0 {
		to = []string{"a@example.test"}
	}
	return domain.NewMessageInput{
		From: "noreply@example.test", To: to, Content: &domain.ContentInput{Subject: "Secret subject", Text: "Secret text"},
	}
}

func tpl(key string, vars map[string]string) domain.NewMessageInput {
	return domain.NewMessageInput{From: "noreply@example.test", To: []string{"a@example.test"}, Template: &domain.TemplateRef{Key: key, Variables: vars}}
}

func (f *sendFixture) invalid() []audit.Entry {
	var out []audit.Entry
	for _, e := range f.audit.Entries() {
		if e.Result == audit.Invalid {
			out = append(out, e)
		}
	}
	return out
}

func problem(t *testing.T, err error) (status int, code string) {
	t.Helper()
	if ve, ok := apperrors.AsValidationError(err); ok {
		return http.StatusUnprocessableEntity, ve.Code
	}
	pe, ok := apperrors.AsProblem(err)
	if !ok {
		t.Fatalf("error = %v, want a problem", err)
	}
	return pe.Status, pe.Code
}

// U9: the checks before the store: the app claim, the sender rules, and the
// number of recipients.
func TestU9_SendChecks(t *testing.T) {
	ctx := context.Background()
	f := newSendFixture(t)
	many := make([]string, 51)
	for i := range many {
		many[i] = "r@example.test"
	}
	other := content()
	other.From = "someone@other.test"
	for name, tc := range map[string]struct {
		cmd    commands.SendMessage
		status int
		code   string
	}{
		"no app claim":      {commands.SendMessage{Input: content(), Principal: auth.Principal{ID: "u1", Type: auth.PrincipalUser}}, 422, commands.CodeSenderNotAllowed},
		"no rule":           {commands.SendMessage{Input: other, Principal: sender}, 422, commands.CodeSenderNotAllowed},
		"51 recipients":     {commands.SendMessage{Input: content(many...), Principal: sender}, 422, domain.CodeValidationFailed},
		"unknown template":  {commands.SendMessage{Input: tpl("nope", map[string]string{}), Principal: sender}, 422, commands.CodeTemplateNotFound},
		"no other app rule": {commands.SendMessage{Input: content(), Principal: auth.Principal{ID: "x", Type: auth.PrincipalService, App: "other"}}, 422, commands.CodeSenderNotAllowed},
	} {
		before := len(f.invalid())
		_, err := f.send.Execute(ctx, tc.cmd)
		status, code := problem(t, err)
		if status != tc.status || code != tc.code {
			t.Errorf("%s: %d %s, want %d %s", name, status, code, tc.status, tc.code)
		}
		if got := len(f.invalid()) - before; got != 1 {
			t.Errorf("%s: %d invalid entries, want 1", name, got)
		}
	}
	if f.messages.Count() != 0 {
		t.Fatalf("a refused send stored %d messages", f.messages.Count())
	}
	// The send of a valid message works with a rule of the kind address.
	f.mem.rules["r1"] = domain.SenderRule{ID: "r1", App: "helpdesk", Kind: domain.KindAddress, Value: "noreply@example.test"}
	if _, err := f.send.Execute(ctx, commands.SendMessage{Input: content(), Principal: sender}); err != nil {
		t.Fatal(err)
	}
}

// U10: a send with only suppressed recipients stores a suppressed message, writes
// the event, and does not queue the message.
func TestU10_AllRecipientsSuppressed(t *testing.T) {
	ctx := context.Background()
	f := newSendFixture(t)
	f.mem.sups["s1"] = domain.Suppression{ID: "s1", Address: "A@Example.test"}
	f.mem.sups["s2"] = domain.Suppression{ID: "s2", Address: "b@example.test"}
	m, err := f.send.Execute(ctx, commands.SendMessage{Input: content("a@example.test", "b@example.test"), Principal: sender})
	if err != nil {
		t.Fatal(err)
	}
	ev := f.events.Events()
	if m.State != domain.StateSuppressed || len(ev) != 1 || ev[0].Type != domain.EventMessageSuppressed || ev[0].Subject != "messages/"+string(m.ID) {
		t.Fatalf("message = %+v, events = %+v", m, ev)
	}
	if n, _ := f.queue.Depth(ctx); n != 0 {
		t.Fatalf("queue depth = %d, want 0", n)
	}
	// With one recipient that is not suppressed, the message is queued.
	m, err = f.send.Execute(ctx, commands.SendMessage{Input: content("a@example.test", "c@example.test"), Principal: sender})
	if err != nil || m.State != domain.StateQueued {
		t.Fatalf("message = %+v, error = %v", m, err)
	}
	if n, _ := f.queue.Depth(ctx); n != 1 {
		t.Fatalf("queue depth = %d, want 1", n)
	}
	if got := f.messages.Count(); got != 2 {
		t.Fatalf("messages = %d", got)
	}
}

// U11: the idempotency rules.
func TestU11_Idempotency(t *testing.T) {
	ctx := context.Background()
	f := newSendFixture(t)
	cmd := commands.SendMessage{Input: content(), IdempotencyKey: "k1", RequestHash: []byte("h1"), Principal: sender}
	first, err := f.send.Execute(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.send.Execute(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID || f.messages.Count() != 1 {
		t.Fatalf("IDs %s and %s, messages = %d", first.ID, second.ID, f.messages.Count())
	}
	before := len(f.invalid())
	cmd.RequestHash = []byte("h2")
	_, err = f.send.Execute(ctx, cmd)
	if status, code := problem(t, err); status != 422 || code != commands.CodeIdempotencyKeyReused || len(f.invalid())-before != 1 {
		t.Fatalf("%d %s, invalid entries = %d", status, code, len(f.invalid())-before)
	}
	f.idem.SetInProgress(idempotency.Key{App: "helpdesk", Key: "busy"})
	_, err = f.send.Execute(ctx, commands.SendMessage{Input: content(), IdempotencyKey: "busy", RequestHash: []byte("h"), Principal: sender})
	pe, ok := apperrors.AsProblem(err)
	if !ok || pe.Status != http.StatusConflict || pe.Code != commands.CodeIdempotencyInProgress || pe.RetryAfter != time.Second {
		t.Fatalf("error = %+v", err)
	}
	if len(f.invalid())-before != 2 || f.messages.Count() != 1 {
		t.Fatalf("invalid entries = %d, messages = %d", len(f.invalid())-before, f.messages.Count())
	}
	// A key belongs to the app. Another app can use the same key.
	f.mem.rules["r2"] = domain.SenderRule{ID: "r2", App: "other", Kind: domain.KindDomain, Value: "example.test"}
	third, err := f.send.Execute(ctx, commands.SendMessage{
		Input: content(), IdempotencyKey: "k1", RequestHash: []byte("h1"), Principal: auth.Principal{ID: "o", Type: auth.PrincipalService, App: "other"},
	})
	if err != nil || third.ID == first.ID {
		t.Fatalf("third = %+v, error = %v", third, err)
	}
}

// U12: the audit entries of a send have no address, no subject, and no content.
func TestU12_SendAudit(t *testing.T) {
	ctx := context.Background()
	f := newSendFixture(t)
	f.mem.sups["s1"] = domain.Suppression{ID: "s1", Address: "supp@example.test"}
	m, err := f.send.Execute(ctx, commands.SendMessage{Input: tpl("welcome", map[string]string{"Name": "Ann"}), Principal: sender})
	if err != nil {
		t.Fatal(err)
	}
	if m.TemplateKey != "welcome" || m.Subject != "Hello Ann" {
		t.Fatalf("the rendered message = %+v", m)
	}
	in := content("a@example.test", "supp@example.test")
	if _, err := f.send.Execute(ctx, commands.SendMessage{Input: in, Principal: sender}); err != nil {
		t.Fatal(err)
	}
	entries := f.audit.Entries()
	if len(entries) != 2 {
		t.Fatalf("entries = %d", len(entries))
	}
	e := entries[0]
	if e.Action != "email:message:send" || e.Result != audit.Success || e.Target == nil || e.Target.Type != "message" || e.Target.ID != string(m.ID) {
		t.Fatalf("entry = %+v", e)
	}
	if e.Details["recipientCount"] != 1 || e.Details["templateKey"] != "welcome" || e.Details["suppressedCount"] != 0 || e.Details["messageId"] != string(m.ID) {
		t.Fatalf("details = %v", e.Details)
	}
	if d := entries[1].Details; d["recipientCount"] != 2 || d["suppressedCount"] != 1 || d["templateKey"] != nil {
		t.Fatalf("details = %v", d)
	}
	for _, e := range entries {
		raw, _ := json.Marshal(e)
		if s := strings.ToLower(string(raw)); strings.Contains(s, "@") || strings.Contains(s, "secret") || strings.Contains(s, "hello") {
			t.Fatalf("the entry has data of the message: %s", raw)
		}
	}
	// A refused send with an address in the body gives one invalid entry with the
	// operation and the code, and no field of the body.
	bad := content("secret-person@example.test")
	bad.Content.Subject = "Secret\r\nBcc: v@evil.test"
	_, err = f.send.Execute(ctx, commands.SendMessage{Input: bad, Principal: sender})
	if status, code := problem(t, err); status != 422 || code != domain.CodeValidationFailed {
		t.Fatalf("%d %s", status, code)
	}
	inv := f.invalid()
	if len(inv) != 1 || inv[0].Action != "email:message:send" || inv[0].Details["code"] != domain.CodeValidationFailed {
		t.Fatalf("invalid entries = %+v", inv)
	}
	raw, _ := json.Marshal(inv[0])
	if s := strings.ToLower(string(raw)); strings.Contains(s, "secret") || strings.Contains(s, "@") || strings.Contains(s, "evil") {
		t.Fatalf("the invalid entry has data of the request: %s", raw)
	}
}

// U17: the checks of a template send and of the limits. Each refused send gives
// one invalid entry, no stored message, and no queue entry.
func TestU17_TemplateAndLimitChecks(t *testing.T) {
	ctx := context.Background()
	f := newSendFixture(t)
	vars := map[string]string{}
	for i := range 51 {
		vars["v"+strings.Repeat("a", i)] = "x"
	}
	refs := make([]string, 101)
	for i := range refs {
		refs[i] = "<a@example.test>"
	}
	with := func(in domain.NewMessageInput, mutate func(*domain.NewMessageInput)) domain.NewMessageInput {
		mutate(&in)
		return in
	}
	for name, tc := range map[string]struct {
		in   domain.NewMessageInput
		code string
	}{
		"unknown key":        {tpl("nope", map[string]string{}), commands.CodeTemplateNotFound},
		"missing variable":   {tpl("welcome", map[string]string{}), domain.CodeTemplateVariablesInvalid},
		"unknown variable":   {tpl("welcome", map[string]string{"Name": "a", "Extra": "b"}), domain.CodeTemplateVariablesInvalid},
		"text over 1 MiB":    {tpl("big", map[string]string{"Note": strings.Repeat("x", 10000)}), domain.CodeTemplateVariablesInvalid},
		"51 variables":       {tpl("welcome", vars), domain.CodeValidationFailed},
		"10001 characters":   {tpl("welcome", map[string]string{"Name": strings.Repeat("x", 10001)}), domain.CodeValidationFailed},
		"variable name":      {tpl("welcome", map[string]string{"Na me": "x"}), domain.CodeValidationFailed},
		"101 references":     {with(tpl("welcome", map[string]string{"Name": "a"}), func(in *domain.NewMessageInput) { in.References = refs }), domain.CodeValidationFailed},
		"999 char reference": {with(tpl("welcome", map[string]string{"Name": "a"}), func(in *domain.NewMessageInput) { in.References = []string{strings.Repeat("a", 999)} }), domain.CodeValidationFailed},
		"LF in the subject":  {tpl("subject", map[string]string{"Name": "x\r\nBcc: v@evil.example"}), domain.CodeValidationFailed},
	} {
		before := len(f.invalid())
		_, err := f.send.Execute(ctx, commands.SendMessage{Input: tc.in, Principal: sender})
		if _, code := problem(t, err); code != tc.code {
			t.Errorf("%s: code = %s, want %s (%v)", name, code, tc.code, err)
		}
		if got := len(f.invalid()) - before; got != 1 {
			t.Errorf("%s: %d invalid entries, want 1", name, got)
		}
	}
	if n, _ := f.queue.Depth(ctx); n != 0 || f.messages.Count() != 0 {
		t.Fatalf("queue depth = %d, messages = %d, want 0", n, f.messages.Count())
	}
	// A template send with all variables works.
	m, err := f.send.Execute(ctx, commands.SendMessage{Input: tpl("welcome", map[string]string{"Name": "Ann"}), Principal: sender})
	if err != nil || m.Text != "Hi Ann. " {
		t.Fatalf("message = %+v, error = %v", m, err)
	}
}

// A send time of more than 7 days is not valid. A send time in the future sets the
// due time of the message.
func TestSendAt(t *testing.T) {
	ctx := context.Background()
	f := newSendFixture(t)
	far := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if _, err := f.send.Execute(ctx, commands.SendMessage{Input: content(), SendAt: &far, Principal: sender}); err == nil {
		t.Fatal("a send time of 9 days must fail")
	}
	later := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	m, err := f.send.Execute(ctx, commands.SendMessage{Input: content(), SendAt: &later, Principal: sender})
	if err != nil {
		t.Fatal(err)
	}
	if due, ok := f.queue.Due(m.ID); !ok || !due.Equal(later) || !m.SendAt.Equal(later) {
		t.Fatalf("due = %s %v, send at = %s", due, ok, m.SendAt)
	}
	// A failed enqueue does not fail the request.
	f.queue.FailEnqueue(io.ErrClosedPipe)
	if _, err := f.send.Execute(ctx, commands.SendMessage{Input: content(), Principal: sender}); err != nil {
		t.Fatalf("a failed enqueue gave %v", err)
	}
}
