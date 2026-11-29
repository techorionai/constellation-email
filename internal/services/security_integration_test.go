//go:build integration

package services_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/techorionai/constellation-email/resources/test/testserver"
)

// I6: PostgreSQL is not available during a template create. The answer is 503
// with Retry-After. The request leaves no audit entry.
func TestI6_DatabaseUnavailable(t *testing.T) {
	_, audits := readers(t)
	db := env.NewDB(t)
	proxy, proxied := env.NewProxy(t, db)
	srv := started(t, testserver.WithDB(proxied))
	admin := adminToken(t)
	mustCreateTemplate(t, srv, admin, "before-outage")
	audited(t, audits, 1)
	// The relay can send an entry to the stream before it marks the row as
	// published. A stop of the database in this gap makes the relay send the
	// entry again after the restart. Wait for the mark, so that the outage
	// starts with no entry in flight.
	waitPublished(t, db, 1)

	proxy.Stop()
	resp := createTemplate(t, srv, admin, templateBody("during-outage"))
	wantProblem(t, "create", resp, http.StatusServiceUnavailable, "unavailable")
	if got := resp.Header.Get("Retry-After"); got != "5" {
		t.Fatalf("Retry-After = %q, want 5", got)
	}
	if got := srv.Ready(); got != http.StatusServiceUnavailable {
		t.Fatalf("/readyz with no database = %d, want 503", got)
	}
	if err := proxy.Start(); err != nil {
		t.Fatal(err)
	}
	waitCount(t, srv, 1, `SELECT count(*) FROM templates`)
	if n := count(t, srv, `SELECT count(*) FROM templates WHERE key = 'during-outage'`); n != 0 {
		t.Fatalf("the failed create left %d rows", n)
	}
	noMoreAudit(t, audits, 1)
	deadline := time.Now().Add(30 * time.Second)
	for {
		if resp = srv.Do(t, http.MethodGet, "/v1/templates", admin, nil); resp.Status == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the service does not recover: status = %d", resp.Status)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// I7: a token with too few scopes, a token with no scope, a token for another
// audience, and an API token that identity does not know.
func TestI7_AccessControl(t *testing.T) {
	_, audits := readers(t)
	srv := started(t)

	// viewer-svc has no write scope: 403 and one denied entry.
	resp := createTemplate(t, srv, viewerToken(t), templateBody("denied"))
	wantStatus(t, "viewer create", resp, http.StatusForbidden)
	entries := audited(t, audits, 1)
	if e := entries[0]; e.Actor != "viewer-svc" || e.Entry.Action != "email:template:create" || e.Entry.Result != "denied" || e.Entry.Target != nil {
		t.Fatalf("audit entry = %+v", e)
	}
	// sender-svc has no sender rule scope: 403 and one denied entry.
	resp = createRule(t, srv, senderToken(t), "helpdesk", "domain", "example.com")
	wantStatus(t, "sender create", resp, http.StatusForbidden)
	entries = audited(t, audits, 2)
	if e := entries[1]; e.Actor != "sender-svc" || e.Entry.Action != "email:sender_rule:create" || e.Entry.Result != "denied" {
		t.Fatalf("audit entry = %+v", e)
	}
	if n := count(t, srv, `SELECT count(*) FROM templates`) + count(t, srv, `SELECT count(*) FROM sender_rules`); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}

	// A client with no role gets no token with a scope of the email service.
	if _, err := env.Source(t, "noroles-svc").Token(context.Background(), "email", templateRead); err == nil {
		t.Fatal("a client with no role must not get a token with an email scope")
	}
	// A token that has other scopes only reads no template: 403 and no audit
	// entry, because a read is not a change.
	narrow := env.Token(t, "viewer-svc", "email", messageRead)
	wantStatus(t, "narrow list", srv.Do(t, http.MethodGet, "/v1/templates", narrow, nil), http.StatusForbidden)
	wantStatus(t, "narrow lookup", lookupSuppression(t, srv, narrow, "a@example.com"), http.StatusForbidden)

	// A token for another audience: 401. An API token that identity does not
	// know goes to the live introspection endpoint and gives 401.
	other := env.Token(t, "email", "identity", "identity:manifest:publish")
	wantStatus(t, "other audience", srv.Do(t, http.MethodGet, "/v1/templates", other, nil), http.StatusUnauthorized)
	wantStatus(t, "random API token", srv.Do(t, http.MethodGet, "/v1/templates", randomAPIToken(), nil), http.StatusUnauthorized)
	wantStatus(t, "no token", srv.Do(t, http.MethodGet, "/v1/templates", "", nil), http.StatusUnauthorized)
	wantStatus(t, "bad token", srv.Do(t, http.MethodGet, "/v1/templates", "not.a.jwt", nil), http.StatusUnauthorized)
	noMoreAudit(t, audits, 2)

	// R7: the token check runs before the parameter check. A bad path or query
	// parameter gives 401 with no token and 403 with too few scopes. The denied
	// attempt of a change writes one audit entry.
	wantStatus(t, "no token, bad id", srv.Do(t, http.MethodDelete, "/v1/templates/not-a-uuid", "", nil), http.StatusUnauthorized)
	wantStatus(t, "no token, bad page size", srv.Do(t, http.MethodGet, "/v1/templates?pageSize=-1", "", nil), http.StatusUnauthorized)
	wantStatus(t, "viewer read, bad page size", srv.Do(t, http.MethodGet, "/v1/templates?pageSize=-1", viewerToken(t), nil), http.StatusBadRequest)
	noMoreAudit(t, audits, 2)
	wantStatus(t, "viewer delete, bad id", srv.Do(t, http.MethodDelete, "/v1/templates/not-a-uuid", viewerToken(t), nil), http.StatusForbidden)
	entries = audited(t, audits, 3)
	if e := entries[2]; e.Actor != "viewer-svc" || e.Entry.Action != "email:template:delete" || e.Entry.Result != "denied" || e.Entry.Target != nil {
		t.Fatalf("audit entry = %+v", e)
	}
	noMoreAudit(t, audits, 3)
}

// I9: the message operations give their real results after the token check, the
// scope check, and the decode of the body (decision D26). A sender with no sender
// rule gets 422 sender_not_allowed. A message that does not exist gives 404. A
// body that matches no branch of the union gives 400. A viewer that sends gets 403
// and one denied entry. No operation gives 501.
func TestI9_MessageOperations(t *testing.T) {
	_, audits := readers(t)
	srv := started(t)
	sender := senderToken(t)

	template := map[string]any{
		"from": "a@example.com", "to": []string{"b@example.com"},
		"template": map[string]any{"key": "welcome", "variables": map[string]string{"Name": "Ann"}},
	}
	content := map[string]any{
		"from": "a@example.com", "to": []string{"b@example.com"},
		"content": map[string]any{"subject": "Hi", "text": "Hello"},
	}
	for label, body := range map[string]map[string]any{"template": template, "content": content} {
		wantProblem(t, "send "+label, srv.Do(t, http.MethodPost, "/v1/messages", sender, jsonBody(t, body)), http.StatusUnprocessableEntity, "sender_not_allowed")
	}
	wantProblem(t, "get", srv.Do(t, http.MethodGet, "/v1/messages/0192f2c4-7b1e-7c3a-9d4e-5a6b7c8d9e0f", sender, nil), http.StatusNotFound, "message_not_found")
	list := srv.Do(t, http.MethodGet, "/v1/messages", sender, nil)
	wantStatus(t, "list", list, http.StatusOK)
	if !strings.Contains(string(list.Body), `"items":[]`) {
		t.Fatalf("list = %s", list.Body)
	}

	wantStatus(t, "no branch", srv.Do(t, http.MethodPost, "/v1/messages", sender, jsonBody(t, map[string]any{"from": "a@example.com", "to": []string{"b@example.com"}})), http.StatusBadRequest)
	wantStatus(t, "both branches", srv.Do(t, http.MethodPost, "/v1/messages", sender, jsonBody(t, map[string]any{
		"from": "a@example.com", "to": []string{"b@example.com"}, "template": template["template"], "content": content["content"],
	})), http.StatusBadRequest)

	viewerSend := env.Token(t, "viewer-svc", "email", messageRead)
	wantStatus(t, "viewer send", srv.Do(t, http.MethodPost, "/v1/messages", viewerSend, jsonBody(t, content)), http.StatusForbidden)

	entries := audited(t, audits, 5)
	want := strings.Repeat("email:message:send=invalid,", 4) + "email:message:send=denied"
	if got := joined(actions(entries)); got != want {
		t.Fatalf("audit = %s", got)
	}
	noMoreAudit(t, audits, 5)
}

// I12: no-store headers on the status codes 200, 201, 202, 204, 400, 401, 403,
// 404, 409, 413, 422, and 503. The 404 of an unknown path, the 405 of an unknown
// method, and the 500 of a panic have them too.
func TestI12_NoStore(t *testing.T) {
	db := env.NewDB(t)
	proxy, proxied := env.NewProxy(t, db)
	srv := started(t, testserver.WithDB(proxied), testserver.WithPanicRoute())
	admin := adminToken(t)
	viewer := viewerToken(t)

	tpl := mustCreateTemplate(t, srv, admin, "nostore")
	wantStatus(t, "sender rule", createRule(t, srv, admin, "sender", "domain", "example.test"), http.StatusCreated)
	big := append(append([]byte(`{"app":"`), bytes.Repeat([]byte("x"), 3<<20)...), []byte(`"}`)...)
	responses := map[int]testserver.Response{
		200: srv.Do(t, http.MethodGet, "/v1/templates", admin, nil),
		201: createRule(t, srv, admin, "helpdesk", "domain", "nostore.example"),
		204: srv.Do(t, http.MethodDelete, "/v1/templates/"+tpl.ID, admin, nil),
		400: srv.Do(t, http.MethodPost, "/v1/sender-rules", admin, []byte("{not json")),
		401: srv.Do(t, http.MethodGet, "/v1/templates", "", nil),
		403: createTemplate(t, srv, viewer, templateBody("x")),
		404: srv.Do(t, http.MethodGet, "/v1/templates/"+tpl.ID, admin, nil),
		409: createRule(t, srv, admin, "helpdesk", "domain", "nostore.example"),
		413: srv.Do(t, http.MethodPost, "/v1/sender-rules", admin, big),
		422: createRule(t, srv, admin, "helpdesk", "domain", "bad"),
		202: srv.Do(t, http.MethodPost, "/v1/messages", senderToken(t), jsonBody(t, map[string]any{
			"from": "a@example.test", "to": []string{"b@example.test"}, "content": map[string]any{"subject": "nostore " + tpl.ID, "text": "Hello"},
		})),
	}
	for status, resp := range responses {
		if resp.Status != status {
			t.Errorf("status = %d, want %d, body = %.200s", resp.Status, status, resp.Body)
		}
		assertNoStore(t, "status "+http.StatusText(status), resp)
	}
	if got := problemOf(t, responses[413]).Code; got != "content_too_large" {
		t.Errorf("413 code = %q", got)
	}
	other := map[string]testserver.Response{
		"404 unknown path":   srv.Do(t, http.MethodGet, "/unknown", "", nil),
		"405 unknown method": srv.Do(t, http.MethodPut, "/v1/templates", admin, nil),
		"500 panic":          srv.Do(t, http.MethodGet, testserver.PanicPath, "", nil),
	}
	for label, resp := range other {
		want := map[string]int{"404 unknown path": 404, "405 unknown method": 405, "500 panic": 500}[label]
		if resp.Status != want {
			t.Errorf("%s: status = %d", label, resp.Status)
		}
		assertNoStore(t, label, resp)
	}
	if bytes.Contains(other["500 panic"].Body, []byte("a@example.com")) {
		t.Errorf("the 500 body has data of the panic: %s", other["500 panic"].Body)
	}

	proxy.Stop()
	resp := srv.Do(t, http.MethodGet, "/v1/templates", admin, nil)
	if resp.Status != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", resp.Status)
	}
	assertNoStore(t, "503", resp)
}

// I13: the logs and the spans of the requests of a suppression flow have no
// address and no token.
func TestI13_NoAddressInLogsAndSpans(t *testing.T) {
	logger, capture := testserver.NewLogCapture()
	srv := started(t, testserver.WithLogger(logger))
	admin := adminToken(t)
	viewer := viewerToken(t)
	random := randomAPIToken()
	const address = "leak.check.7f3a@example.com"

	wantStatus(t, "create", createSuppression(t, srv, admin, address), http.StatusCreated)
	wantStatus(t, "same", createSuppression(t, srv, admin, strings.ToUpper(address)), http.StatusConflict)
	wantStatus(t, "lookup", lookupSuppression(t, srv, admin, address), http.StatusOK)
	wantStatus(t, "lookup bad", lookupSuppression(t, srv, admin, "not an address leak.check.7f3a"), http.StatusBadRequest)
	wantStatus(t, "denied", createSuppression(t, srv, viewer, "other.leak.7f3a@example.com"), http.StatusForbidden)
	wantStatus(t, "random token", srv.Do(t, http.MethodGet, "/v1/suppressions", random, nil), http.StatusUnauthorized)
	wantStatus(t, "rule", createRule(t, srv, admin, "helpdesk", "address", "rule.leak.7f3a@example.com"), http.StatusCreated)

	time.Sleep(settle)
	logs, traces := capture.Text(), spans.Text()
	if !strings.Contains(logs, "executor") || spans.Count() == 0 {
		t.Fatalf("no record of the requests: logs %.300s, spans %d", logs, spans.Count())
	}
	for _, secret := range []string{"leak.check.7f3a", "other.leak.7f3a", "rule.leak.7f3a", admin, viewer, random} {
		for label, text := range map[string]string{"log": logs, "span": traces} {
			if strings.Contains(strings.ToLower(text), strings.ToLower(secret)) {
				t.Errorf("the %s has the secret %.12q", label, secret)
			}
		}
	}
}

// I19: the lookup of a suppression and the 7 write operations never give 429.
// The 503 response has Retry-After 5.
func TestI19_NoTooManyRequests(t *testing.T) {
	db := env.NewDB(t)
	proxy, proxied := env.NewProxy(t, db)
	srv := started(t, testserver.WithDB(proxied))
	admin := adminToken(t)
	tpl := mustCreateTemplate(t, srv, admin, "no-429")
	rl := createRule(t, srv, admin, "helpdesk", "domain", "no429.example")
	var r rule
	rl.JSON(t, &r)
	sp := createSuppression(t, srv, admin, "no429@example.com")
	var s suppression
	sp.JSON(t, &s)

	calls := func() []testserver.Response {
		return []testserver.Response{
			lookupSuppression(t, srv, admin, "no429@example.com"),
			createTemplate(t, srv, admin, templateBody("no-429")),
			srv.Do(t, http.MethodPatch, "/v1/templates/"+tpl.ID, admin, jsonBody(t, map[string]any{"description": "d"})),
			srv.Do(t, http.MethodDelete, "/v1/templates/"+tpl.ID, admin, nil),
			createRule(t, srv, admin, "helpdesk", "domain", "no429.example"),
			srv.Do(t, http.MethodDelete, "/v1/sender-rules/"+r.ID, admin, nil),
			createSuppression(t, srv, admin, "no429@example.com"),
			srv.Do(t, http.MethodDelete, "/v1/suppressions/"+s.ID, admin, nil),
		}
	}
	for i, resp := range calls() {
		if resp.Status == http.StatusTooManyRequests || resp.Status >= 500 {
			t.Errorf("call %d: status = %d", i, resp.Status)
		}
	}
	proxy.Stop()
	for i, resp := range calls() {
		if resp.Status != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "5" {
			t.Errorf("call %d with no database: status = %d, Retry-After = %q", i, resp.Status, resp.Header.Get("Retry-After"))
		}
	}
}

// waitPublished waits until the relay marks n rows of the audit outbox as
// published. It uses a direct connection to the database, not the proxy, so
// that no stale connection stays in a pool when the proxy stops.
func waitPublished(t *testing.T, db testserver.DB, n int) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, string(db.URL))
	if err != nil {
		t.Fatalf("connect to the database: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var got int
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM platform_audit_outbox WHERE published_at IS NOT NULL`).Scan(&got); err != nil {
			t.Fatalf("count the published audit rows: %v", err)
		}
		if got >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("published audit rows = %d after 30 seconds, want %d", got, n)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
