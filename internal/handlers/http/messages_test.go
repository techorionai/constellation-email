package httpapi_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/auth"
	platformmock "github.com/techorionai/constellation-platform-go/resources/test/mock"

	"github.com/techorionai/constellation-email/internal/app/commands"
	"github.com/techorionai/constellation-email/internal/app/queries"
	"github.com/techorionai/constellation-email/internal/domain"
	httpapi "github.com/techorionai/constellation-email/internal/handlers/http"
)

type exec[C, R any] func(ctx context.Context, c C) (R, error)

func (f exec[C, R]) Execute(ctx context.Context, c C) (R, error) { return f(ctx, c) }

const messageID = "0198a1b2-0000-7000-8000-000000000001"

func sampleMessage() domain.Message {
	at := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	return domain.Message{
		ID: messageID, SenderApp: "helpdesk", State: domain.StateQueued, From: "noreply@example.test", Subject: "Secret subject",
		Text: "Secret text", SendAt: at, CreatedAt: at, UpdatedAt: at,
		Recipients: []domain.Recipient{{Address: "a@example.test", Kind: domain.KindTo, State: domain.RecipientPending}},
	}
}

type serverFixture struct {
	srv     http.Handler
	sends   []commands.SendMessage
	invalid []string
}

func newServer(t *testing.T) *serverFixture {
	t.Helper()
	f := &serverFixture{}
	all := []string{"email:message:send", "email:message:read", "email:template:read", "email:template:write", "email:sender:read",
		"email:sender:write", "email:suppression:read", "email:suppression:write"}
	api := httpapi.New(httpapi.Deps{
		SendMessage: exec[commands.SendMessage, domain.Message](func(_ context.Context, c commands.SendMessage) (domain.Message, error) {
			f.sends = append(f.sends, c)
			return sampleMessage(), nil
		}),
		GetMessage: exec[queries.GetMessage, domain.Message](func(context.Context, queries.GetMessage) (domain.Message, error) {
			return sampleMessage(), nil
		}),
		ListMessages: exec[queries.ListMessages, queries.ListMessagesResult](func(context.Context, queries.ListMessages) (queries.ListMessagesResult, error) {
			return queries.ListMessagesResult{Items: []domain.Message{sampleMessage()}}, nil
		}),
		Verifier: &platformmock.Verifier{VerifyFunc: func(context.Context, string) (auth.Principal, error) {
			return auth.Principal{ID: "svc", Type: auth.PrincipalService, App: "helpdesk", Scopes: all, ClientID: "svc"}, nil
		}},
		Scopes: mustTable(t),
		AuditInvalid: func(_ context.Context, _ auth.Principal, action, _, _, code string) {
			f.invalid = append(f.invalid, action+" "+code)
		},
	})
	f.srv = api.Handler()
	return f
}

func (f *serverFixture) do(method, path, body string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer token")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	return rec
}

const contentBody = `{"from":"noreply@example.test","to":["a@example.test"],"content":{"subject":"Hi","text":"Body"}}`

// U18 (a): the 3 message routes work with a valid request. No response is a 501.
func TestU18_MessageRoutes(t *testing.T) {
	f := newServer(t)
	rec := f.do(http.MethodPost, "/v1/messages", contentBody, map[string]string{"Idempotency-Key": "key-1"})
	if rec.Code != http.StatusAccepted || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Pragma") != "no-cache" {
		t.Fatalf("send: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if strings.Contains(rec.Body.String(), "Secret") || strings.Contains(rec.Body.String(), "subject") {
		t.Fatalf("the response has the subject or the text: %s", rec.Body)
	}
	if len(f.sends) != 1 || f.sends[0].IdempotencyKey != "key-1" || f.sends[0].Principal.App != "helpdesk" ||
		len(f.sends[0].RequestHash) != 32 || f.sends[0].Input.Content == nil || f.sends[0].Input.Content.Subject != "Hi" {
		t.Fatalf("command = %+v", f.sends)
	}
	// The same data in another form gives the same hash.
	f.do(http.MethodPost, "/v1/messages", `{ "content": {"text":"Body","subject":"Hi"}, "to":["a@example.test"], "from":"noreply@example.test" }`,
		map[string]string{"Idempotency-Key": "key-1"})
	if len(f.sends) != 2 || !bytes.Equal(f.sends[0].RequestHash, f.sends[1].RequestHash) {
		t.Fatal("the same request in another form must give the same hash")
	}
	for _, path := range []string{"/v1/messages/" + messageID, "/v1/messages"} {
		rec := f.do(http.MethodGet, path, "", nil)
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "Secret") {
			t.Fatalf("GET %s: the response has the subject or the text", path)
		}
	}
	// No route of the contract gives 501.
	table := mustTable(t)
	for pattern := range table {
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.ReplaceAll(path, "{id}", messageID)
		body := ""
		if method == http.MethodPost || method == http.MethodPatch {
			body = "{}"
		}
		if rec := newServer(t).do(method, path, body, nil); rec.Code == http.StatusNotImplemented {
			t.Errorf("%s gives 501", pattern)
		}
	}
}

// U18 (b): a body that breaks the schema of the contract gives 400 and one
// invalid audit entry. The command does not run.
func TestU18_SchemaViolationsGive400(t *testing.T) {
	many := `"` + strings.Repeat(`a@example.test","`, 50) + `a@example.test"`
	for name, tc := range map[string]struct {
		body   string
		header map[string]string
	}{
		"both template and content": {`{"from":"a@example.test","to":["b@example.test"],"template":{"key":"k","variables":{}},"content":{"subject":"s","text":"t"}}`, nil},
		"neither":                   {`{"from":"a@example.test","to":["b@example.test"]}`, nil},
		"51 to addresses":           {`{"from":"a@example.test","to":[` + many + `],"content":{"subject":"s","text":"t"}}`, nil},
		"no to address":             {`{"from":"a@example.test","to":[],"content":{"subject":"s","text":"t"}}`, nil},
		"not JSON":                  {`{`, nil},
		"key with a control char":   {contentBody, map[string]string{"Idempotency-Key": "a\tb"}},
		"key of 256 characters":     {contentBody, map[string]string{"Idempotency-Key": strings.Repeat("k", 256)}},
	} {
		f := newServer(t)
		rec := f.do(http.MethodPost, "/v1/messages", tc.body, tc.header)
		if rec.Code != http.StatusBadRequest || len(f.sends) != 0 || len(f.invalid) != 1 || f.invalid[0] != "email:message:send invalid_request" {
			t.Errorf("%s: status = %d, sends = %d, invalid = %v, body = %s", name, rec.Code, len(f.sends), f.invalid, rec.Body)
		}
	}
}
