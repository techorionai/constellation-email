package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/auth"
	platformmock "github.com/techorionai/constellation-platform-go/resources/test/mock"

	"github.com/techorionai/constellation-email/internal/adapters/memory"
	"github.com/techorionai/constellation-email/internal/app/queries"
	"github.com/techorionai/constellation-email/internal/domain"
	httpapi "github.com/techorionai/constellation-email/internal/handlers/http"
	"github.com/techorionai/constellation-email/internal/ports/inbound"
)

const (
	hostile = "From: Eve <eve@example.test>\r\nSubject: hello\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain\r\n\r\nbody\r\n" +
		"--b\r\nContent-Type: text/html\r\nContent-Disposition: attachment; filename=\"=?UTF-8?Q?a=0D=0Ab=22=2Ehtml?=\"\r\n\r\n<script>x</script>\r\n" +
		"--b\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"=?UTF-8?B?csOpc3Vtw6kucGRm?=\"\r\n\r\nPDF\r\n--b--\r\n"
	noFileName = "From: a@example.test\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: application/zip\r\nContent-Disposition: attachment\r\n\r\nZIP\r\n--b--\r\n"
)

type inboundFixture struct {
	h     http.Handler
	store *memory.Inbound
	audit *platformmock.AuditWriter
	seq   int
}

func (f *inboundFixture) add(t *testing.T, raw string, at time.Time, finish func(c inbound.Claim, s *memory.Inbound)) string {
	t.Helper()
	f.seq++
	id := fmt.Sprintf("0198a1b2-0000-7000-8000-%012d", f.seq)
	ok, err := f.store.Insert(context.Background(), inbound.New{
		ID: id, Now: at, Receipt: domain.InboundReceipt{
			NotificationID: "n", ProviderRef: domain.ProviderRef{Provider: "test", ID: id}, ReceivedAt: at,
			Recipients: []domain.Address{"a@example.test"}, Content: domain.InboundContent{Raw: []byte(raw)},
			Verdicts: domain.Verdicts{Spam: domain.VerdictPass, Virus: domain.VerdictGray, SPF: domain.VerdictPass, DKIM: domain.VerdictPass, DMARC: domain.VerdictPass},
		},
	})
	if err != nil || !ok {
		t.Fatalf("insert: %v %v", ok, err)
	}
	c, err := f.store.Claim(context.Background(), at, time.Minute, 10)
	if err != nil {
		t.Fatal(err)
	}
	finish(c, f.store)
	return id
}

func (f *inboundFixture) available(t *testing.T, raw string, at time.Time) string {
	t.Helper()
	return f.add(t, raw, at, func(c inbound.Claim, s *memory.Inbound) {
		m, err := domain.ParseInbound([]byte(raw), domain.DefaultInboundLimits(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := s.Store(context.Background(), c, inbound.Result{Raw: []byte(raw), Message: m}, at); err != nil || !ok {
			t.Fatalf("store: %v %v", ok, err)
		}
	})
}

func newInboundFixture(t *testing.T, failAudit bool) *inboundFixture {
	t.Helper()
	f := &inboundFixture{store: memory.NewInbound(), audit: &platformmock.AuditWriter{}}
	if failAudit {
		f.audit.WriteFunc = func(context.Context, ...audit.Entry) error { return errors.New("audit database down") }
	}
	reader := queries.InboundReader{Store: f.store, Tx: &platformmock.Transactor{}, Audit: f.audit}
	list, err := queries.NewListInboundMessages(reader)
	if err != nil {
		t.Fatal(err)
	}
	get, err := queries.NewGetInboundMessage(reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := queries.NewGetInboundRaw(reader, 2)
	if err != nil {
		t.Fatal(err)
	}
	att, err := queries.NewGetInboundAttachment(reader, domain.DefaultInboundLimits(), 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	scopes := map[string][]string{
		"none": nil, "message": {"email:message:read"}, "inbound": {"email:inbound:read"},
	}
	api := httpapi.New(httpapi.Deps{
		ListInboundMessages: list, GetInboundMessage: get, GetInboundRaw: raw, GetInboundAttachment: att,
		Verifier: &platformmock.Verifier{VerifyFunc: func(_ context.Context, token string) (auth.Principal, error) {
			sc, ok := scopes[token]
			if !ok {
				return auth.Principal{}, auth.ErrInvalidToken
			}
			return auth.Principal{ID: "svc", Type: auth.PrincipalService, App: "helpdesk", Scopes: sc, ClientID: "svc"}, nil
		}},
		Scopes: mustTable(t),
	})
	f.h = api.Handler()
	return f
}

func (f *inboundFixture) get(token, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

var t0 = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

func problemCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &p)
	return p.Code
}

// U13: the scope check and the parameter checks of the 4 read operations.
func TestU13_InboundOperations(t *testing.T) {
	f := newInboundFixture(t, false)
	id := f.available(t, hostile, t0)
	other := f.available(t, noFileName, t0.Add(time.Second))
	paths := []string{
		"/v1/inbound-messages", "/v1/inbound-messages/" + id, "/v1/inbound-messages/" + id + "/raw",
		"/v1/inbound-messages/" + id + "/attachments/0",
	}
	for _, p := range paths {
		for token, want := range map[string]int{"none": 403, "message": 403, "inbound": 200} {
			if rec := f.get(token, p); rec.Code != want {
				t.Errorf("GET %s with %s: status = %d, want %d", p, token, rec.Code, want)
			}
		}
		if rec := f.get("unknown", p); rec.Code != 401 {
			t.Errorf("GET %s with a bad token: status = %d, want 401", p, rec.Code)
		}
	}
	if rec := f.get("inbound", "/v1/inbound-messages/"+id+"/attachments/200"); rec.Code != 400 {
		t.Errorf("index 200: status = %d, want 400", rec.Code)
	}
	if rec := f.get("inbound", "/v1/inbound-messages/"+other+"/attachments/2"); rec.Code != 404 || problemCode(t, rec) != "attachment_not_found" {
		t.Errorf("index 2 of a message with 1 attachment: status = %d, code = %s", rec.Code, problemCode(t, rec))
	}
	if rec := f.get("inbound", "/v1/inbound-messages?receivedFrom=2026-11-28T10:00:00Z&receivedTo=2026-11-28T10:00:00Z"); rec.Code != 400 || problemCode(t, rec) != "invalid_parameter" {
		t.Errorf("equal range: status = %d, code = %s", rec.Code, problemCode(t, rec))
	}
	// A token of a list with other filters.
	f.available(t, noFileName, t0.Add(2*time.Second))
	rec := f.get("inbound", "/v1/inbound-messages?pageSize=1")
	var page struct {
		NextPageToken string `json:"nextPageToken"`
		Items         []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.NextPageToken == "" || len(page.Items) != 1 {
		t.Fatalf("page: %s", rec.Body.String())
	}
	if r := f.get("inbound", "/v1/inbound-messages?pageSize=1&receivedFrom=2026-01-01T00:00:00Z&pageToken="+page.NextPageToken); r.Code != 400 || problemCode(t, r) != "invalid_page_token" {
		t.Errorf("token with other filters: status = %d, code = %s", r.Code, problemCode(t, r))
	}
	if r := f.get("inbound", "/v1/inbound-messages?pageSize=1&pageToken="+page.NextPageToken); r.Code != 200 {
		t.Errorf("next page: status = %d", r.Code)
	}
	// The message has the contract fields.
	rec = f.get("inbound", "/v1/inbound-messages/"+id)
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	from, _ := m["from"].([]any)
	if len(from) != 1 || m["subject"] != "hello" || m["text"] == nil {
		t.Errorf("message = %v", m)
	}
	if v, _ := m["verdicts"].(map[string]any); v["virus"] != "gray" {
		t.Errorf("verdicts = %v", m["verdicts"])
	}
}

// U13a: only a message with the state available is visible.
func TestU13a_Visibility(t *testing.T) {
	f := newInboundFixture(t, false)
	visible := f.available(t, noFileName, t0)
	pending := f.add(t, noFileName, t0.Add(time.Second), func(inbound.Claim, *memory.Inbound) {})
	unreadable := f.add(t, "x", t0.Add(2*time.Second), func(c inbound.Claim, s *memory.Inbound) {
		_, _ = s.Fail(context.Background(), c, domain.InboundUnreadable, t0)
	})
	virus := f.add(t, noFileName, t0.Add(3*time.Second), func(c inbound.Claim, s *memory.Inbound) {
		_, _ = s.Fail(context.Background(), c, domain.InboundVirusDetected, t0)
	})
	var page struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	rec := f.get("inbound", "/v1/inbound-messages")
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || len(page.Items) != 1 || page.Items[0].ID != visible {
		t.Fatalf("list = %s", rec.Body.String())
	}
	for _, id := range []string{pending, unreadable, virus} {
		for _, suffix := range []string{"", "/raw", "/attachments/0"} {
			rec := f.get("inbound", "/v1/inbound-messages/"+id+suffix)
			if rec.Code != 404 || problemCode(t, rec) != "inbound_message_not_found" {
				t.Errorf("GET %s%s: status = %d, code = %s", id, suffix, rec.Code, problemCode(t, rec))
			}
		}
	}
}

// U14: the download headers. A hostile file name does not reach a header.
func TestU14_DownloadHeaders(t *testing.T) {
	f := newInboundFixture(t, false)
	id := f.available(t, hostile, t0)
	raw := f.get("inbound", "/v1/inbound-messages/"+id+"/raw")
	h := raw.Header()
	if h.Get("Content-Type") != "message/rfc822" || h.Get("Content-Disposition") != `attachment; filename="`+id+`.eml"` ||
		h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" || h.Get("Pragma") != "no-cache" {
		t.Errorf("raw headers = %v", h)
	}
	if raw.Body.String() != hostile {
		t.Error("the raw body changed")
	}
	att := f.get("inbound", "/v1/inbound-messages/"+id+"/attachments/0")
	h = att.Header()
	if h.Get("Content-Type") != "application/octet-stream" || h.Get("Content-Disposition") != "attachment; filename*=UTF-8''ab.html" ||
		h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" {
		t.Errorf("attachment headers = %v", h)
	}
	for k, v := range h {
		for _, s := range v {
			if strings.ContainsAny(s, "\r\n") {
				t.Errorf("the header %s has CR or LF: %q", k, s)
			}
		}
	}
	if att.Body.String() != "<script>x</script>" {
		t.Errorf("attachment body = %q", att.Body.String())
	}
	// The non-ASCII name has the RFC 8187 form.
	utf := f.get("inbound", "/v1/inbound-messages/"+id+"/attachments/1")
	if got := utf.Header().Get("Content-Disposition"); got != "attachment; filename*=UTF-8''r%C3%A9sum%C3%A9.pdf" {
		t.Errorf("Content-Disposition = %q", got)
	}
	// The name in get is the same safe name.
	var m struct {
		Attachments []struct {
			Filename string `json:"filename"`
		} `json:"attachments"`
	}
	_ = json.Unmarshal(f.get("inbound", "/v1/inbound-messages/"+id).Body.Bytes(), &m)
	if len(m.Attachments) < 2 || m.Attachments[0].Filename != "ab.html" || m.Attachments[1].Filename != "résumé.pdf" {
		t.Errorf("attachments = %+v", m.Attachments)
	}
	// A part with no name has no filename in get and attachment-<index> in the header.
	other := f.available(t, noFileName, t0.Add(time.Second))
	var n struct {
		Attachments []map[string]any `json:"attachments"`
	}
	_ = json.Unmarshal(f.get("inbound", "/v1/inbound-messages/"+other).Body.Bytes(), &n)
	if len(n.Attachments) != 1 || n.Attachments[0]["filename"] != nil {
		t.Errorf("attachments = %+v", n.Attachments)
	}
	if got := f.get("inbound", "/v1/inbound-messages/"+other+"/attachments/0").Header().Get("Content-Disposition"); got != "attachment; filename*=UTF-8''attachment-0" {
		t.Errorf("Content-Disposition = %q", got)
	}
}

// U20: the read audit entry.
func TestU20_ReadAudit(t *testing.T) {
	f := newInboundFixture(t, false)
	id := f.available(t, hostile, t0)
	check := func(label string, want int) {
		t.Helper()
		if n := len(f.audit.Entries()); n != want {
			t.Fatalf("%s: %d audit entries, want %d", label, n, want)
		}
	}
	f.get("inbound", "/v1/inbound-messages/"+id)
	check("get", 1)
	f.get("inbound", "/v1/inbound-messages/"+id+"/raw")
	check("getRaw", 2)
	f.get("inbound", "/v1/inbound-messages/"+id+"/attachments/0")
	check("getAttachment", 3)
	f.get("inbound", "/v1/inbound-messages?pageSize=1")
	check("list", 4)
	f.available(t, noFileName, t0.Add(time.Second))
	rec := f.get("inbound", "/v1/inbound-messages?pageSize=1")
	var page struct {
		NextPageToken string `json:"nextPageToken"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &page)
	check("list again", 5)
	f.get("inbound", "/v1/inbound-messages?pageSize=1&pageToken="+page.NextPageToken)
	check("list with a page token", 5)
	f.get("inbound", "/v1/inbound-messages/0198a1b2-0000-7000-8000-00000000ffff")
	check("unknown ID", 6)
	entries := f.audit.Entries()
	if last := entries[5]; last.Result != audit.Invalid || last.Details["result"] != "not_found" {
		t.Errorf("the entry of the unknown ID = %+v", last)
	}
	for _, e := range entries {
		if e.Action != domain.AuditInboundMessageRead {
			t.Errorf("action = %q", e.Action)
		}
		if text := fmt.Sprintf("%+v", e); strings.Contains(text, "example.test") || strings.Contains(text, "hello") || strings.Contains(text, ".html") || strings.Contains(text, "script") {
			t.Errorf("the entry has an address, a subject, a file name, or content: %s", text)
		}
	}
	if e := entries[0]; e.Target == nil || e.Target.ID != id || e.Details["operation"] != "InboundMessages_get" {
		t.Errorf("entry 0 = %+v", e)
	}

	// A failed audit write gives 503 and no content.
	g := newInboundFixture(t, true)
	gid := g.available(t, hostile, t0)
	for _, p := range []string{"", "/raw", "/attachments/0"} {
		rec := g.get("inbound", "/v1/inbound-messages/"+gid+p)
		if rec.Code != 503 || strings.Contains(rec.Body.String(), "hello") || strings.Contains(rec.Body.String(), "script") {
			t.Errorf("GET %s with a failed audit: status = %d, body = %.80s", p, rec.Code, rec.Body.String())
		}
	}
	if rec := g.get("inbound", "/v1/inbound-messages"); rec.Code != 503 {
		t.Errorf("list with a failed audit: status = %d", rec.Code)
	}
}

// slowWriter is a client that does not read. Write blocks until release closes.
type slowWriter struct {
	*httptest.ResponseRecorder
	entered chan struct{}
	release chan struct{}
}

func (w *slowWriter) Write(b []byte) (int, error) {
	w.entered <- struct{}{}
	<-w.release
	return w.ResponseRecorder.Write(b)
}

// R19: a slow client keeps its slot of the semaphore until the response is written.
// With all slots held by slow clients, a new request gets a 503 error and does not
// read the raw bytes. The slot is free after the write ends.
func TestSlowClientsHoldTheSlots(t *testing.T) {
	f := newInboundFixture(t, false)
	id := f.available(t, hostile, t0)
	for _, suffix := range []string{"/raw", "/attachments/0"} {
		release := make(chan struct{})
		entered := make(chan struct{}, 2)
		done := make(chan struct{}, 2)
		for range 2 { // the fixture has 2 slots
			go func() {
				req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/inbound-messages/"+id+suffix, nil)
				req.Header.Set("Authorization", "Bearer inbound")
				f.h.ServeHTTP(&slowWriter{ResponseRecorder: httptest.NewRecorder(), entered: entered, release: release}, req)
				done <- struct{}{}
			}()
		}
		<-entered
		<-entered // both responses are in the write, so both slots are held
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/inbound-messages/"+id+suffix, nil)
		req.Header.Set("Authorization", "Bearer inbound")
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		cancel()
		if rec.Code != 503 {
			t.Errorf("%s: status with all slots held = %d, want 503", suffix, rec.Code)
		}
		close(release)
		<-done
		<-done
		if rec := f.get("inbound", "/v1/inbound-messages/"+id+suffix); rec.Code != 200 {
			t.Errorf("%s: status after the writes = %d, want 200", suffix, rec.Code)
		}
	}
}
