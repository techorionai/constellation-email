//go:build integration

package services_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/resources/test/testserver"
)

func wantStatus(t *testing.T, label string, resp testserver.Response, status int) {
	t.Helper()
	if resp.Status != status {
		t.Fatalf("%s: status = %d, want %d, body = %s", label, resp.Status, status, resp.Body)
	}
}

func wantProblem(t *testing.T, label string, resp testserver.Response, status int, code string) {
	t.Helper()
	wantStatus(t, label, resp, status)
	if got := problemOf(t, resp).Code; got != code {
		t.Fatalf("%s: code = %q, want %q", label, got, code)
	}
}

// I2: admin-svc creates, gets, updates, lists, and deletes a template. Each
// change writes one audit entry. No event comes on the event stream.
func TestI2_TemplateLifecycle(t *testing.T) {
	events, audits := readers(t)
	srv := started(t)
	admin := adminToken(t)

	created := mustCreateTemplate(t, srv, admin, "lifecycle")
	if created.Key != "lifecycle" || created.HTML == nil || len(created.Variables) != 1 {
		t.Fatalf("created = %+v", created)
	}
	resp := srv.Do(t, http.MethodGet, "/v1/templates/"+created.ID, admin, nil)
	wantStatus(t, "get", resp, http.StatusOK)
	resp = srv.Do(t, http.MethodPatch, "/v1/templates/"+created.ID, admin, jsonBody(t, map[string]any{"subject": "New {{.Name}}"}))
	wantStatus(t, "update", resp, http.StatusOK)
	var updated tmpl
	resp.JSON(t, &updated)
	if updated.Subject != "New {{.Name}}" || updated.Text != "Hi {{.Name}}" {
		t.Fatalf("updated = %+v", updated)
	}
	resp = srv.Do(t, http.MethodGet, "/v1/templates", admin, nil)
	wantStatus(t, "list", resp, http.StatusOK)
	var page tmplPage
	resp.JSON(t, &page)
	if len(page.Items) != 1 || page.Items[0].ID != created.ID {
		t.Fatalf("list = %+v", page)
	}
	wantStatus(t, "delete", srv.Do(t, http.MethodDelete, "/v1/templates/"+created.ID, admin, nil), http.StatusNoContent)

	entries := audited(t, audits, 3)
	if got := joined(actions(entries)); got != "email:template:create=success,email:template:update=success,email:template:delete=success" {
		t.Fatalf("audit = %s", got)
	}
	if got := events.Settle(settle); len(got) != 0 {
		t.Fatalf("events = %d, want 0", len(got))
	}
}

// I3: a template create with a duplicate key, and with a bad template. Each
// gives one invalid audit entry.
func TestI3_TemplateCreateRefused(t *testing.T) {
	_, audits := readers(t)
	srv := started(t)
	admin := adminToken(t)
	mustCreateTemplate(t, srv, admin, "dup")
	audited(t, audits, 1)

	wantProblem(t, "duplicate", createTemplate(t, srv, admin, templateBody("dup")), http.StatusConflict, "template_key_taken")
	bad := templateBody("bad")
	bad["text"] = "Hi {{.Nope}}"
	resp := createTemplate(t, srv, admin, bad)
	wantProblem(t, "bad template", resp, http.StatusUnprocessableEntity, "template_syntax_invalid")
	if p := problemOf(t, resp); len(p.Errors) == 0 || p.Errors[0].Field != "/text" {
		t.Fatalf("errors = %+v", p.Errors)
	}
	entries := audited(t, audits, 3)
	if got := joined(actions(entries[1:])); got != "email:template:create=invalid,email:template:create=invalid" {
		t.Fatalf("audit = %s", got)
	}
	noMoreAudit(t, audits, 3)
	if n := count(t, srv, `SELECT count(*) FROM templates`); n != 1 {
		t.Fatalf("templates = %d, want 1", n)
	}
}

// I4: sender rules. A create, the same create again, a list with the filter app,
// a delete, and the delete again.
func TestI4_SenderRules(t *testing.T) {
	_, audits := readers(t)
	srv := started(t)
	admin := adminToken(t)

	resp := createRule(t, srv, admin, "helpdesk", "domain", "Example.COM")
	wantStatus(t, "create", resp, http.StatusCreated)
	var r rule
	resp.JSON(t, &r)
	if r.Value != "example.com" {
		t.Fatalf("value = %q, want example.com", r.Value)
	}
	wantProblem(t, "same rule", createRule(t, srv, admin, "helpdesk", "domain", "example.com"), http.StatusConflict, "sender_rule_exists")
	wantStatus(t, "other app", createRule(t, srv, admin, "portal", "domain", "example.com"), http.StatusCreated)

	resp = srv.Do(t, http.MethodGet, "/v1/sender-rules?app=helpdesk", admin, nil)
	wantStatus(t, "list", resp, http.StatusOK)
	var page rulePage
	resp.JSON(t, &page)
	if len(page.Items) != 1 || page.Items[0].ID != r.ID {
		t.Fatalf("list = %+v", page)
	}
	wantStatus(t, "delete", srv.Do(t, http.MethodDelete, "/v1/sender-rules/"+r.ID, admin, nil), http.StatusNoContent)
	wantProblem(t, "delete again", srv.Do(t, http.MethodDelete, "/v1/sender-rules/"+r.ID, admin, nil), http.StatusNotFound, "sender_rule_not_found")

	entries := audited(t, audits, 5)
	want := "email:sender_rule:create=success,email:sender_rule:create=invalid,email:sender_rule:create=success," +
		"email:sender_rule:delete=success,email:sender_rule:delete=invalid"
	if got := joined(actions(entries)); got != want {
		t.Fatalf("audit = %s", got)
	}
	noMoreAudit(t, audits, 5)
}

// I5: suppressions. A manual create for A@Example.com, the same address in lower
// case, a lookup, a delete, a lookup again, and a delete again. No audit entry
// has the address.
func TestI5_Suppressions(t *testing.T) {
	_, audits := readers(t)
	srv := started(t)
	admin := adminToken(t)

	resp := createSuppression(t, srv, admin, "A@Example.com")
	wantStatus(t, "create", resp, http.StatusCreated)
	var s suppression
	resp.JSON(t, &s)
	if s.Reason != "manual" || s.Address != "A@Example.com" {
		t.Fatalf("suppression = %+v", s)
	}
	wantProblem(t, "same address", createSuppression(t, srv, admin, "a@example.com"), http.StatusConflict, "suppression_exists")
	resp = lookupSuppression(t, srv, admin, "a@EXAMPLE.com")
	wantStatus(t, "lookup", resp, http.StatusOK)
	var found suppression
	resp.JSON(t, &found)
	if found.ID != s.ID {
		t.Fatalf("lookup = %+v", found)
	}
	wantStatus(t, "delete", srv.Do(t, http.MethodDelete, "/v1/suppressions/"+s.ID, admin, nil), http.StatusNoContent)
	wantProblem(t, "lookup again", lookupSuppression(t, srv, admin, "a@example.com"), http.StatusNotFound, "suppression_not_found")
	wantProblem(t, "delete again", srv.Do(t, http.MethodDelete, "/v1/suppressions/"+s.ID, admin, nil), http.StatusNotFound, "suppression_not_found")

	evs := audits.WaitEvents(4)
	entries := testserver.Audit(t, evs)
	want := "email:suppression:create=success,email:suppression:create=invalid,email:suppression:delete=success,email:suppression:delete=invalid"
	if got := joined(actions(entries)); got != want {
		t.Fatalf("audit = %s", got)
	}
	noAddress(t, evs, "example")
	noMoreAudit(t, audits, 4)
}

// I14: the page size and the page token. The size 0 and 201 give 400. A token
// of 513 characters, a changed token, a token of another operation, and a token
// with other filters give 400 invalid_page_token.
func TestI14_Paging(t *testing.T) {
	srv := started(t)
	admin := adminToken(t)
	for _, key := range []string{"page-a", "page-b", "page-c"} {
		mustCreateTemplate(t, srv, admin, key)
	}
	for _, addr := range []string{"p1@example.com", "p2@example.com"} {
		wantStatus(t, "suppression", createSuppression(t, srv, admin, addr), http.StatusCreated)
	}
	list := func(path string) testserver.Response { return srv.Do(t, http.MethodGet, path, admin, nil) }

	for path, status := range map[string]int{
		"/v1/templates?pageSize=0": 400, "/v1/templates?pageSize=1": 200, "/v1/templates?pageSize=200": 200, "/v1/templates?pageSize=201": 400,
	} {
		if resp := list(path); resp.Status != status {
			t.Errorf("%s: status = %d, want %d", path, resp.Status, status)
		}
	}
	resp := list("/v1/templates?pageSize=2")
	var page tmplPage
	resp.JSON(t, &page)
	if len(page.Items) != 2 || page.NextPageToken == "" {
		t.Fatalf("page = %+v", page)
	}
	resp = list("/v1/templates?pageSize=2&pageToken=" + page.NextPageToken)
	var next tmplPage
	resp.JSON(t, &next)
	if len(next.Items) != 1 || next.NextPageToken != "" {
		t.Fatalf("next page = %+v", next)
	}

	changed := []byte(page.NextPageToken)
	if changed[8] == 'A' {
		changed[8] = 'B'
	} else {
		changed[8] = 'A'
	}
	resp = list("/v1/suppressions?pageSize=1")
	var sp suppressionPage
	resp.JSON(t, &sp)
	if sp.NextPageToken == "" {
		t.Fatalf("suppression page = %+v", sp)
	}
	resp = list("/v1/suppressions?pageSize=1&reason=manual")
	var withFilter suppressionPage
	resp.JSON(t, &withFilter)
	for label, path := range map[string]string{
		"513 characters":  "/v1/templates?pageToken=" + strings.Repeat("A", 513),
		"changed token":   "/v1/templates?pageToken=" + string(changed),
		"other operation": "/v1/suppressions?pageToken=" + page.NextPageToken,
		"other filters":   "/v1/suppressions?reason=bounce&pageToken=" + withFilter.NextPageToken,
	} {
		wantProblem(t, label, list(path), http.StatusBadRequest, "invalid_page_token")
	}
}

// I15: an update with an empty body, and the get, update, and delete of a
// template that does not exist. A sender rule with a Unicode domain.
func TestI15_RefusedWrites(t *testing.T) {
	_, audits := readers(t)
	srv := started(t)
	admin := adminToken(t)
	tpl := mustCreateTemplate(t, srv, admin, "refused")
	audited(t, audits, 1)
	missing := "0192f2c4-7b1e-7c3a-9d4e-5a6b7c8d9e0f"

	wantProblem(t, "empty update", srv.Do(t, http.MethodPatch, "/v1/templates/"+tpl.ID, admin, jsonBody(t, map[string]any{})), http.StatusBadRequest, "empty_update")
	wantProblem(t, "get", srv.Do(t, http.MethodGet, "/v1/templates/"+missing, admin, nil), http.StatusNotFound, "template_not_found")
	wantProblem(t, "update", srv.Do(t, http.MethodPatch, "/v1/templates/"+missing, admin, jsonBody(t, map[string]any{"text": "x"})), http.StatusNotFound, "template_not_found")
	wantProblem(t, "delete", srv.Do(t, http.MethodDelete, "/v1/templates/"+missing, admin, nil), http.StatusNotFound, "template_not_found")
	wantProblem(t, "unicode domain", createRule(t, srv, admin, "helpdesk", "domain", "bücher.example"), http.StatusUnprocessableEntity, "validation_failed")

	entries := audited(t, audits, 5)
	want := "email:template:update=invalid,email:template:update=invalid,email:template:delete=invalid,email:sender_rule:create=invalid"
	if got := joined(actions(entries[1:])); got != want {
		t.Fatalf("audit = %s", got)
	}
	noMoreAudit(t, audits, 5)
}

// I16: a template subject with CR and LF is refused on create and on update. A
// render with a value that has CR and LF in the subject gives validation_failed.
func TestI16_HeaderInjection(t *testing.T) {
	_, audits := readers(t)
	srv := started(t)
	admin := adminToken(t)
	subject := "a\r\nBcc: x@y.example"

	body := templateBody("inject")
	body["subject"] = subject
	wantProblem(t, "create", createTemplate(t, srv, admin, body), http.StatusUnprocessableEntity, "validation_failed")

	body = templateBody("inject-update")
	body["subject"] = "Re {{.Name}}"
	resp := createTemplate(t, srv, admin, body)
	wantStatus(t, "create valid", resp, http.StatusCreated)
	var tpl tmpl
	resp.JSON(t, &tpl)
	wantProblem(t, "update", srv.Do(t, http.MethodPatch, "/v1/templates/"+tpl.ID, admin, jsonBody(t, map[string]any{"subject": subject})),
		http.StatusUnprocessableEntity, "validation_failed")

	// The domain test hook: render the stored template with a value that has CR
	// and LF.
	resp = srv.Do(t, http.MethodGet, "/v1/templates/"+tpl.ID, admin, nil)
	var got tmpl
	resp.JSON(t, &got)
	vars := make([]domain.Variable, 0, len(got.Variables))
	for _, v := range got.Variables {
		vars = append(vars, domain.Variable{Name: v.Name, Required: v.Required})
	}
	_, v := domain.RenderTemplate(domain.Template{Key: got.Key, Subject: got.Subject, Text: got.Text, Variables: vars},
		map[string]string{"Name": "x\r\nBcc: x@y.example"})
	if v == nil || v.Code != domain.CodeValidationFailed {
		t.Fatalf("render violation = %+v", v)
	}
	entries := audited(t, audits, 3)
	if got := joined(actions(entries)); got != "email:template:create=invalid,email:template:create=success,email:template:update=invalid" {
		t.Fatalf("audit = %s", got)
	}
}

// I17: a PATCH with html set to an empty string deletes the HTML part. A PATCH
// with text set to an empty string is refused.
func TestI17_EmptyHTMLAndText(t *testing.T) {
	_, audits := readers(t)
	srv := started(t)
	admin := adminToken(t)
	tpl := mustCreateTemplate(t, srv, admin, "html-delete")
	if tpl.HTML == nil {
		t.Fatal("the template must have an HTML part")
	}
	audited(t, audits, 1)
	resp := srv.Do(t, http.MethodPatch, "/v1/templates/"+tpl.ID, admin, jsonBody(t, map[string]any{"html": ""}))
	wantStatus(t, "update html", resp, http.StatusOK)
	resp = srv.Do(t, http.MethodGet, "/v1/templates/"+tpl.ID, admin, nil)
	wantStatus(t, "get", resp, http.StatusOK)
	var got tmpl
	resp.JSON(t, &got)
	if got.HTML != nil || strings.Contains(string(resp.Body), `"html"`) {
		t.Fatalf("the template still has an HTML part: %s", resp.Body)
	}
	wantProblem(t, "empty text", srv.Do(t, http.MethodPatch, "/v1/templates/"+tpl.ID, admin, jsonBody(t, map[string]any{"text": ""})),
		http.StatusUnprocessableEntity, "validation_failed")

	entries := audited(t, audits, 3)
	if fields, _ := entries[1].Entry.Details["changedFields"].([]any); len(fields) != 1 || fields[0] != "html" {
		t.Fatalf("details = %v", entries[1].Entry.Details)
	}
	if entries[2].Entry.Result != "invalid" {
		t.Fatalf("entry = %+v", entries[2].Entry)
	}
}

// I18: the 7 write operations write the entries of decision D7. The entry of a
// rule of the kind address has no value. No entry has an address.
func TestI18_AuditEntries(t *testing.T) {
	_, audits := readers(t)
	srv := started(t)
	admin := adminToken(t)

	tpl := mustCreateTemplate(t, srv, admin, "audit-all")
	wantStatus(t, "update", srv.Do(t, http.MethodPatch, "/v1/templates/"+tpl.ID, admin, jsonBody(t, map[string]any{"description": "d"})), http.StatusOK)
	wantStatus(t, "delete template", srv.Do(t, http.MethodDelete, "/v1/templates/"+tpl.ID, admin, nil), http.StatusNoContent)
	resp := createRule(t, srv, admin, "helpdesk", "address", "Noreply@Secret-Host.example")
	wantStatus(t, "rule address", resp, http.StatusCreated)
	var addrRule rule
	resp.JSON(t, &addrRule)
	resp = createRule(t, srv, admin, "helpdesk", "domain", "sender-host.example")
	wantStatus(t, "rule domain", resp, http.StatusCreated)
	var domRule rule
	resp.JSON(t, &domRule)
	wantStatus(t, "delete rule", srv.Do(t, http.MethodDelete, "/v1/sender-rules/"+addrRule.ID, admin, nil), http.StatusNoContent)
	resp = createSuppression(t, srv, admin, "person@secret-host.example")
	wantStatus(t, "suppression", resp, http.StatusCreated)
	var sup suppression
	resp.JSON(t, &sup)
	wantStatus(t, "delete suppression", srv.Do(t, http.MethodDelete, "/v1/suppressions/"+sup.ID, admin, nil), http.StatusNoContent)

	evs := audits.WaitEvents(8)
	entries := testserver.Audit(t, evs)
	type want struct{ action, target, id string }
	wants := []want{
		{"email:template:create", "template", tpl.ID},
		{"email:template:update", "template", tpl.ID},
		{"email:template:delete", "template", tpl.ID},
		{"email:sender_rule:create", "sender_rule", addrRule.ID},
		{"email:sender_rule:create", "sender_rule", domRule.ID},
		{"email:sender_rule:delete", "sender_rule", addrRule.ID},
		{"email:suppression:create", "suppression", sup.ID},
		{"email:suppression:delete", "suppression", sup.ID},
	}
	for i, w := range wants {
		e := entries[i].Entry
		if e.Action != w.action || e.Result != "success" || e.Target == nil || e.Target.Type != w.target || e.Target.ID != w.id {
			t.Errorf("entry %d = %+v, want %+v", i, e, w)
		}
	}
	if _, has := entries[3].Entry.Details["value"]; has || entries[3].Entry.Details["kind"] != "address" {
		t.Errorf("the address rule details = %v", entries[3].Entry.Details)
	}
	if entries[4].Entry.Details["value"] != "sender-host.example" {
		t.Errorf("the domain rule details = %v", entries[4].Entry.Details)
	}
	noAddress(t, evs, "secret-host", "noreply", "person")
}
