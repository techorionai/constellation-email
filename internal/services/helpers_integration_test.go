//go:build integration

package services_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/techorionai/constellation-email/resources/test/testserver"
)

// env is the shared containers of the package.
var env *testserver.Env

// spans keeps the finished spans of all services of the tests. TestMain installs
// it before the first service starts.
var spans *testserver.SpanCapture

func TestMain(m *testing.M) {
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader())))
	spans = testserver.InstallSpanCapture()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	e, err := testserver.NewEnv(ctx)
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "the test environment does not start: %v\n", err)
		os.Exit(1)
	}
	env = e
	code := m.Run()
	env.Close()
	closeMiniStack()
	os.Exit(code)
}

// Scopes of the contract.
const (
	messageSend    = "email:message:send"
	messageRead    = "email:message:read"
	messageReadAll = "email:message:read_all"
	templateRead   = "email:template:read"
	templateWrite  = "email:template:write"
	senderRead     = "email:sender:read"
	senderWrite    = "email:sender:write"
	suppressRead   = "email:suppression:read"
	suppressWrite  = "email:suppression:write"
)

// started starts a service and waits until it is ready.
func started(t *testing.T, opts ...testserver.Option) *testserver.Server {
	t.Helper()
	srv := env.Start(t, opts...)
	srv.WaitReady(t)
	return srv
}

// adminToken is a token of the client admin-svc, which has the role email:admin,
// with all scopes.
func adminToken(t *testing.T) string {
	t.Helper()
	return env.Token(t, "admin-svc", "email", messageSend, messageRead, messageReadAll,
		templateRead, templateWrite, senderRead, senderWrite, suppressRead, suppressWrite)
}

// senderToken is a token of the client sender-svc, which has the role
// email:sender.
func senderToken(t *testing.T) string {
	t.Helper()
	return env.Token(t, "sender-svc", "email", messageSend, messageRead, templateRead)
}

// viewerToken is a token of the client viewer-svc, which has the role
// email:viewer.
func viewerToken(t *testing.T) string {
	t.Helper()
	return env.Token(t, "viewer-svc", "email", messageRead, messageReadAll, templateRead, senderRead, suppressRead)
}

func jsonBody(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type tmpl struct {
	ID          string  `json:"id"`
	Key         string  `json:"key"`
	Description *string `json:"description"`
	Subject     string  `json:"subject"`
	Text        string  `json:"text"`
	HTML        *string `json:"html"`
	Variables   []struct {
		Name     string `json:"name"`
		Required bool   `json:"required"`
	} `json:"variables"`
}

type tmplPage struct {
	Items         []tmpl `json:"items"`
	NextPageToken string `json:"nextPageToken"`
}

type rule struct {
	ID    string `json:"id"`
	App   string `json:"app"`
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type rulePage struct {
	Items         []rule `json:"items"`
	NextPageToken string `json:"nextPageToken"`
}

type suppression struct {
	ID      string `json:"id"`
	Address string `json:"address"`
	Reason  string `json:"reason"`
}

type suppressionPage struct {
	Items         []suppression `json:"items"`
	NextPageToken string        `json:"nextPageToken"`
}

type problem struct {
	Code   string `json:"code"`
	Status int    `json:"status"`
	Errors []struct {
		Field string `json:"field"`
		Code  string `json:"code"`
	} `json:"errors"`
}

func problemOf(t *testing.T, resp testserver.Response) problem {
	t.Helper()
	var p problem
	resp.JSON(t, &p)
	return p
}

// templateBody is a valid body of a template create.
func templateBody(key string) map[string]any {
	return map[string]any{
		"key": key, "subject": "Hello {{.Name}}", "text": "Hi {{.Name}}", "html": "<p>Hi {{.Name}}</p>",
		"variables": []map[string]any{{"name": "Name", "required": true}},
	}
}

func createTemplate(t *testing.T, srv *testserver.Server, token string, body map[string]any) testserver.Response {
	t.Helper()
	return srv.Do(t, http.MethodPost, "/v1/templates", token, jsonBody(t, body))
}

func mustCreateTemplate(t *testing.T, srv *testserver.Server, token, key string) tmpl {
	t.Helper()
	resp := createTemplate(t, srv, token, templateBody(key))
	if resp.Status != http.StatusCreated {
		t.Fatalf("create template: status = %d, body = %s", resp.Status, resp.Body)
	}
	var out tmpl
	resp.JSON(t, &out)
	return out
}

func createRule(t *testing.T, srv *testserver.Server, token, app, kind, value string) testserver.Response {
	t.Helper()
	return srv.Do(t, http.MethodPost, "/v1/sender-rules", token, jsonBody(t, map[string]string{"app": app, "kind": kind, "value": value}))
}

func createSuppression(t *testing.T, srv *testserver.Server, token, address string) testserver.Response {
	t.Helper()
	return srv.Do(t, http.MethodPost, "/v1/suppressions", token, jsonBody(t, map[string]string{"address": address}))
}

func lookupSuppression(t *testing.T, srv *testserver.Server, token, address string) testserver.Response {
	t.Helper()
	return srv.Do(t, http.MethodPost, "/v1/suppressions:lookup", token, jsonBody(t, map[string]string{"address": address}))
}

// count returns the result of a query that selects one number in the database
// of the service.
func count(t *testing.T, srv *testserver.Server, query string, args ...any) int {
	t.Helper()
	var n int
	if err := srv.Pool(t).QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return n
}

// waitCount waits until a query gives the number want.
func waitCount(t *testing.T, srv *testserver.Server, want int, query string, args ...any) {
	t.Helper()
	waitCountWithin(t, 60*time.Second, srv, want, query, args...)
}

// waitCountWithin is waitCount with a timeout that the caller gives.
func waitCountWithin(t *testing.T, within time.Duration, srv *testserver.Server, want int, query string, args ...any) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		got := count(t, srv, query, args...)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s gives %d after %s, want %d", query, got, within, want)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// readers makes the readers of the event stream and of the audit stream. Make
// them before the first request of a test.
func readers(t *testing.T) (events, audits *testserver.StreamReader) {
	t.Helper()
	return env.NewStreamReader(t, testserver.EventStream), env.NewStreamReader(t, testserver.AuditStream)
}

// settle is the time that a test waits to show that no entry arrives.
const settle = 1500 * time.Millisecond

// audited waits for n audit entries after the start of the reader.
func audited(t *testing.T, audits *testserver.StreamReader, n int) []testserver.AuditEntry {
	t.Helper()
	return testserver.Audit(t, audits.WaitEvents(n))
}

// noMoreAudit shows that no entry beyond n arrives.
func noMoreAudit(t *testing.T, audits *testserver.StreamReader, n int) []testserver.AuditEntry {
	t.Helper()
	evs := audits.Settle(settle)
	if len(evs) != n {
		t.Fatalf("audit entries = %d, want %d", len(evs), n)
	}
	return testserver.Audit(t, evs)
}

// randomAPIToken makes a string with the format of a personal API token: the
// prefix cpat_ and 43 characters of the base64url alphabet.
func randomAPIToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return "cpat_" + base64.RawURLEncoding.EncodeToString(b)
}

func assertNoStore(t *testing.T, label string, resp testserver.Response) {
	t.Helper()
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s: Cache-Control = %q, want no-store", label, got)
	}
	if got := resp.Header.Get("Pragma"); got != "no-cache" {
		t.Errorf("%s: Pragma = %q, want no-cache", label, got)
	}
}

func joined(s []string) string { return strings.Join(s, ",") }

// actions returns the actions and the results of audit entries as text, for a
// short check, for example "email:template:create=success".
func actions(entries []testserver.AuditEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Entry.Action+"="+e.Entry.Result)
	}
	return out
}

// noAddress checks that no audit entry has an address. It also checks the extra
// texts, for example the local part of an address.
func noAddress(t *testing.T, evs []testserver.CloudEvent, needles ...string) {
	t.Helper()
	for _, ev := range evs {
		text := strings.ToLower(string(ev.Data))
		if strings.Contains(text, "@") {
			t.Errorf("the audit entry has an address: %s", text)
		}
		for _, n := range needles {
			if strings.Contains(text, strings.ToLower(n)) {
				t.Errorf("the audit entry has %q: %s", n, text)
			}
		}
	}
}
