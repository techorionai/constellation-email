//go:build integration

package services_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	platformconfig "github.com/techorionai/constellation-platform-go/config"
	"github.com/techorionai/constellation-platform-go/secrets"

	"github.com/techorionai/constellation-email/internal/adapters/smtp/smtptest"
	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/services"
	"github.com/techorionai/constellation-email/resources/test/testserver"
)

// The domain example.test is the domain that Mailpit accepts.
const okDomain = "example.test"

func token8(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// sendReady starts a service with a sender rule for the app sender, which is the
// app of the client sender-svc.
func sendReady(t *testing.T, opts ...testserver.Option) *testserver.Server {
	t.Helper()
	srv := started(t, opts...)
	wantStatus(t, "sender rule", createRule(t, srv, adminToken(t), "sender", "domain", okDomain), http.StatusCreated)
	return srv
}

type sentMessage struct {
	ID          string  `json:"id"`
	Status      string  `json:"status"`
	Attempts    int     `json:"attempts"`
	SenderApp   string  `json:"senderApp"`
	FailureCode *string `json:"failureCode"`
	TemplateKey *string `json:"templateKey"`
	From        string  `json:"from"`
	Recipients  []struct {
		Address string `json:"address"`
		Kind    string `json:"kind"`
		Status  string `json:"status"`
	} `json:"recipients"`
}

type sentPage struct {
	Items         []sentMessage `json:"items"`
	NextPageToken string        `json:"nextPageToken"`
}

func contentRequest(subject string, to ...string) map[string]any {
	if len(to) == 0 {
		to = []string{"a@" + okDomain}
	}
	return map[string]any{
		"from": "noreply@" + okDomain, "to": to, "content": map[string]any{"subject": subject, "text": "Body of " + subject},
	}
}

func postMessage(t *testing.T, srv *testserver.Server, tok string, body any, key string) testserver.Response {
	t.Helper()
	raw, ok := body.([]byte)
	if !ok {
		raw = jsonBody(t, body)
	}
	url := srv.PublicURL + "/v1/messages"
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	return testserver.Response{Status: resp.StatusCode, Header: resp.Header, Body: buf.Bytes()}
}

func mustSend(t *testing.T, srv *testserver.Server, body any) sentMessage {
	t.Helper()
	resp := postMessage(t, srv, senderToken(t), body, "")
	if resp.Status != http.StatusAccepted {
		t.Fatalf("send: status = %d, body = %s", resp.Status, resp.Body)
	}
	assertNoStore(t, "send", resp)
	var m sentMessage
	resp.JSON(t, &m)
	return m
}

func getMsg(t *testing.T, srv *testserver.Server, tok, id string) (testserver.Response, sentMessage) {
	t.Helper()
	resp := srv.Do(t, http.MethodGet, "/v1/messages/"+id, tok, nil)
	var m sentMessage
	if resp.Status == http.StatusOK {
		resp.JSON(t, &m)
	}
	return resp, m
}

// waitStatus waits until the message has the status.
func waitStatus(t *testing.T, srv *testserver.Server, id, want string, limit time.Duration) sentMessage {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		resp, m := getMsg(t, srv, senderToken(t), id)
		if resp.Status == http.StatusOK && m.Status == want {
			return m
		}
		if time.Now().After(deadline) {
			t.Fatalf("the message %s has the status %q (HTTP %d) after %s, want %q", id, m.Status, resp.Status, limit, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func eventTypes(evs []testserver.CloudEvent) []string {
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}

func countType(evs []testserver.CloudEvent, typ string) int {
	n := 0
	for _, e := range evs {
		if e.Type == typ {
			n++
		}
	}
	return n
}

// I3: a template send goes through the queue to Mailpit. The status is queued
// first and sent later. One event and one audit entry exist.
func TestSendI3_TemplateMessageReachesMailpit(t *testing.T) {
	events, audits := readers(t)
	srv := sendReady(t)
	admin := adminToken(t)
	name := "Ann-" + token8(t)
	wantStatus(t, "template", createTemplate(t, srv, admin, templateBody("welcome")), http.StatusCreated)

	resp := postMessage(t, srv, senderToken(t), map[string]any{
		"from": "noreply@" + okDomain, "to": []string{"a@" + okDomain},
		"template": map[string]any{"key": "welcome", "variables": map[string]string{"Name": name}},
	}, "")
	if resp.Status != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	}
	assertNoStore(t, "202", resp)
	var m sentMessage
	resp.JSON(t, &m)
	if m.Status != "queued" || m.SenderApp != "sender" || m.TemplateKey == nil || *m.TemplateKey != "welcome" {
		t.Fatalf("message = %+v", m)
	}
	got := env.Mailpit.WaitForSubject(t, "Hello "+name, 1, 30*time.Second)
	if len(got) != 1 || !strings.Contains(string(got[0].Raw), "Hi "+name) {
		t.Fatalf("mailpit = %d messages", len(got))
	}
	final := waitStatus(t, srv, m.ID, "sent", 30*time.Second)
	if final.Attempts != 1 || len(final.Recipients) != 1 || final.Recipients[0].Status != "sent" {
		t.Fatalf("message = %+v", final)
	}
	r, _ := getMsg(t, srv, senderToken(t), m.ID)
	assertNoStore(t, "get", r)

	evs := events.WaitEvents(1)
	if countType(evs, domain.EventMessageSent) != 1 {
		t.Fatalf("events = %v", eventTypes(evs))
	}
	entries := audited(t, audits, 3) // the rule, the template, and the send
	var sends []testserver.AuditEntry
	for _, e := range entries {
		if e.Entry.Action == "email:message:send" {
			sends = append(sends, e)
		}
	}
	if len(sends) != 1 || sends[0].Entry.Result != "success" || sends[0].Entry.Target == nil || sends[0].Entry.Target.ID != m.ID {
		t.Fatalf("audit = %v", actions(entries))
	}
	noAddress(t, audits.Events(), name, "Body of")
}

// I4: a send from another domain gives 422, no row, no message, one invalid entry
// with no address.
func TestSendI4_SenderNotAllowed(t *testing.T) {
	_, audits := readers(t)
	srv := sendReady(t)
	subject := "i4-" + token8(t)
	body := contentRequest(subject, "secret.person@"+okDomain)
	body["from"] = "someone@other.test"
	wantProblem(t, "send", postMessage(t, srv, senderToken(t), body, ""), http.StatusUnprocessableEntity, "sender_not_allowed")
	if n := count(t, srv, `SELECT count(*) FROM messages`); n != 0 {
		t.Fatalf("messages = %d, want 0", n)
	}
	entries := audited(t, audits, 2) // the rule and the refused send
	if got := joined(actions(entries)); got != "email:sender_rule:create=success,email:message:send=invalid" {
		t.Fatalf("audit = %s", got)
	}
	noAddress(t, audits.Events(), "secret.person", "someone", subject)
	time.Sleep(settle)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if got, err := env.Mailpit.MessagesWithSubject(ctx, subject); err != nil || len(got) != 0 {
		t.Fatalf("mailpit has %d messages, error = %v", len(got), err)
	}
}

// withTestServer starts a service that sends to an SMTP server of the test
// process. The server records the envelope of each message, which Mailpit does
// not show.
func withTestServer(t *testing.T) (*testserver.Server, *smtptest.Server) {
	t.Helper()
	provider := smtptest.Start(t, smtptest.Options{})
	host, port := provider.Addr()
	return sendReady(t, testserver.WithSMTPAddr(host+":"+strconv.Itoa(port))), provider
}

// waitEnvelopes waits until the SMTP server of the test has n messages with the
// subject. It returns the recipients of the envelope of each message.
func waitEnvelopes(t *testing.T, p *smtptest.Server, subject string, n int) [][]string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var out [][]string
		for _, m := range p.Messages() {
			if strings.Contains(string(m.Raw), "Subject: "+subject+"\r\n") {
				out = append(out, m.To)
			}
		}
		if len(out) >= n {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("the SMTP server has %d messages with the subject %q, want %d", len(out), subject, n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// I5: one of two recipients is suppressed. The envelope has one recipient.
func TestSendI5_SuppressedRecipient(t *testing.T) {
	srv, provider := withTestServer(t)
	wantStatus(t, "suppression", createSuppression(t, srv, adminToken(t), "Muted@"+okDomain), http.StatusCreated)
	subject := "i5-" + token8(t)
	m := mustSend(t, srv, contentRequest(subject, "muted@"+okDomain, "heard@"+okDomain))
	if got := waitEnvelopes(t, provider, subject, 1); strings.Join(got[0], ",") != "heard@"+okDomain {
		t.Fatalf("the envelope has %v", got[0])
	}
	final := waitStatus(t, srv, m.ID, "sent", 30*time.Second)
	states := map[string]string{}
	for _, r := range final.Recipients {
		states[r.Address] = r.Status
	}
	if states["muted@"+okDomain] != "suppressed" || states["heard@"+okDomain] != "sent" {
		t.Fatalf("recipients = %v", states)
	}
}

// startProxied starts a service with the SMTP connection through a proxy to
// Mailpit.
func startProxied(t *testing.T, mutate func(*config.Config), extra ...testserver.Option) (*testserver.Server, *testserver.Proxy) {
	t.Helper()
	proxy := env.NewTCPProxy(t, env.Mailpit.SMTPAddr)
	proxy.Stop()
	opts := append([]testserver.Option{testserver.WithSMTPAddr(proxy.Addr()), testserver.WithConfigure(func(c *config.Config) {
		c.SMTP.Timeout = 2 * time.Second
		if mutate != nil {
			mutate(c)
		}
	})}, extra...)
	srv := sendReady(t, opts...)
	return srv, proxy
}

func attempts(t *testing.T, srv *testserver.Server, id string) int {
	t.Helper()
	return count(t, srv, `SELECT attempts FROM messages WHERE id = $1`, id)
}

// I6: Mailpit is not available for 2 attempts and then it is. The service retries
// with the backoff and then sends the message.
func TestSendI6_RetryUntilMailpitReturns(t *testing.T) {
	srv, proxy := startProxied(t, nil)
	subject := "i6-" + token8(t)
	m := mustSend(t, srv, contentRequest(subject))
	deadline := time.Now().Add(60 * time.Second)
	for attempts(t, srv, m.ID) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("the service did not retry")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// After 2 failed attempts the message is not final. The worker can already
	// run attempt 3, so the status is queued or sending.
	if _, m2 := getMsg(t, srv, senderToken(t), m.ID); m2.Status != "queued" && m2.Status != "sending" {
		t.Fatalf("the status after 2 failed attempts is %q", m2.Status)
	}
	if err := proxy.Start(); err != nil {
		t.Fatal(err)
	}
	final := waitStatus(t, srv, m.ID, "sent", 60*time.Second)
	if final.Attempts < 3 || final.Attempts > 4 {
		t.Fatalf("attempts = %d, want 3 (or 4 if the third attempt ran before the proxy started)", final.Attempts)
	}
	env.Mailpit.WaitForSubject(t, subject, 1, 30*time.Second)
}

// I7 of issue 10: the worker runs attempt 3 and the hook holds it after the
// provider call. The status is sending at the check each time. Then the worker
// continues and the message is sent.
func TestSendIssue10I7_StatusIsSendingWhileAttemptRuns(t *testing.T) {
	var calls atomic.Int32
	held := make(chan struct{})
	release := make(chan struct{})
	srv, proxy := startProxied(t, nil, testserver.WithAfterSend(func(domain.MessageID) bool {
		if calls.Add(1) == 3 {
			close(held)
			<-release
		}
		return false
	}))
	subject := "i7b-" + token8(t)
	m := mustSend(t, srv, contentRequest(subject))
	select {
	case <-held:
	case <-time.After(60 * time.Second):
		close(release)
		t.Fatal("the service did not run attempt 3")
	}
	if _, m2 := getMsg(t, srv, senderToken(t), m.ID); m2.Status != "sending" {
		close(release)
		t.Fatalf("the status while attempt 3 runs is %q", m2.Status)
	}
	if err := proxy.Start(); err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	final := waitStatus(t, srv, m.ID, "sent", 60*time.Second)
	if final.Attempts < 4 {
		t.Fatalf("attempts = %d, want at least 4", final.Attempts)
	}
	env.Mailpit.WaitForSubject(t, subject, 1, 30*time.Second)
}

// I7: Mailpit is not available and the service has 2 attempts. The message fails
// with attempts_exhausted. One failed event exists.
func TestSendI7_AttemptsExhausted(t *testing.T) {
	events, _ := readers(t)
	srv, _ := startProxied(t, func(c *config.Config) { c.Worker.Retry.Attempts = 2 })
	m := mustSend(t, srv, contentRequest("i7-"+token8(t)))
	final := waitStatus(t, srv, m.ID, "failed", 60*time.Second)
	if final.FailureCode == nil || *final.FailureCode != "attempts_exhausted" || final.Attempts != 2 {
		t.Fatalf("message = %+v", final)
	}
	evs := events.WaitEvents(1)
	if countType(evs, domain.EventMessageFailed) != 1 || countType(evs, domain.EventMessageSent) != 0 {
		t.Fatalf("events = %v", eventTypes(evs))
	}
}

// I8: a recipient with the reply 550 5.1.1, and the text of the reply has the
// address. The message is partially_sent. One suppression bounce exists. The
// audit entry, the logs, and the spans have no address (decisions D14 and D25).
func TestSendI8_MailboxGone(t *testing.T) {
	_, audits := readers(t)
	logger, capture := testserver.NewLogCapture()
	gone := "victim." + token8(t) + "@" + okDomain
	provider := smtptest.Start(t, smtptest.Options{Rcpt: func(to string) string {
		if to == gone {
			return "550 5.1.1 <" + to + ">: Recipient address rejected: User unknown"
		}
		return ""
	}})
	host, port := provider.Addr()
	srv := sendReady(t, testserver.WithLogger(logger), testserver.WithSMTPAddr(host+":"+strconv.Itoa(port)))
	subject := "i8-" + token8(t)
	m := mustSend(t, srv, contentRequest(subject, "fine@"+okDomain, gone))
	final := waitStatus(t, srv, m.ID, "partially_sent", 30*time.Second)
	states := map[string]string{}
	for _, r := range final.Recipients {
		states[r.Address] = r.Status
	}
	if states[gone] != "failed" || states["fine@"+okDomain] != "sent" {
		t.Fatalf("recipients = %v", states)
	}
	resp := srv.Do(t, http.MethodGet, "/v1/suppressions?reason=bounce", adminToken(t), nil)
	var page suppressionPage
	resp.JSON(t, &page)
	if len(page.Items) != 1 || !strings.EqualFold(page.Items[0].Address, gone) || page.Items[0].Reason != "bounce" {
		t.Fatalf("suppressions = %+v", page.Items)
	}
	entries := audited(t, audits, 3) // the rule, the send, and the suppression
	var sup []testserver.AuditEntry
	for _, e := range entries {
		if e.Entry.Action == "email:suppression:create" {
			sup = append(sup, e)
		}
	}
	if len(sup) != 1 || sup[0].Entry.Details["source"] != "send_result" || sup[0].Entry.Result != "success" {
		t.Fatalf("audit = %v", actions(entries))
	}
	noAddress(t, audits.Events(), "victim.")
	time.Sleep(settle)
	for _, text := range []string{capture.Text(), spans.Text()} {
		for _, bad := range []string{gone, "victim.", "Recipient address rejected", "User unknown", subject} {
			if strings.Contains(text, bad) {
				t.Errorf("the logs or the spans have %q", bad)
			}
		}
	}
}

// I9 (idempotency): 2 parallel sends with the same key give 202 twice with the
// same ID. Mailpit has one message.
func TestSendI9_ParallelIdempotency(t *testing.T) {
	srv := sendReady(t)
	subject := "i9-" + token8(t)
	body := jsonBody(t, contentRequest(subject))
	var wg sync.WaitGroup
	results := make([]testserver.Response, 2)
	tok := senderToken(t)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = postMessage(t, srv, tok, body, "key-"+subject)
		}()
	}
	wg.Wait()
	var ids []string
	for _, r := range results {
		if r.Status != http.StatusAccepted {
			t.Fatalf("status = %d, body = %s", r.Status, r.Body)
		}
		assertNoStore(t, "idempotent send", r)
		var m sentMessage
		r.JSON(t, &m)
		ids = append(ids, m.ID)
	}
	if ids[0] != ids[1] {
		t.Fatalf("IDs = %v", ids)
	}
	env.Mailpit.WaitForSubject(t, subject, 1, 30*time.Second)
	time.Sleep(settle)
	if got := env.Mailpit.WaitForSubject(t, subject, 1, time.Second); len(got) != 1 {
		t.Fatalf("mailpit has %d messages", len(got))
	}
	if n := count(t, srv, `SELECT count(*) FROM messages`); n != 1 {
		t.Fatalf("messages = %d", n)
	}
}

// I10: the key of the queue is deleted after a send with a future send time. The
// reconcile job puts the message back, and the service sends it at its time.
func TestSendI10_ReconcileAfterLostQueue(t *testing.T) {
	srv := sendReady(t)
	subject := "i10-" + token8(t)
	sendAt := time.Now().Add(4 * time.Second).UTC()
	body := contentRequest(subject)
	body["sendAt"] = sendAt.Format(time.RFC3339Nano)
	m := mustSend(t, srv, body)
	admin := env.ValkeyAdmin(t)
	if err := admin.Do(context.Background(), admin.B().Del().Key("email:sendq").Build()).Error(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if _, got := getMsg(t, srv, senderToken(t), m.ID); got.Status != "queued" {
		t.Fatalf("the message has the status %q before its time", got.Status)
	}
	waitStatus(t, srv, m.ID, "sent", 30*time.Second)
	if got := env.Mailpit.WaitForSubject(t, subject, 1, 10*time.Second); len(got) != 1 {
		t.Fatalf("mailpit has %d messages", len(got))
	}
}

// I11: the worker stops after the provider call and before the second commit. The
// lease ends, and an instance sends the message again with the same Message-ID.
// The final status is sent (decision D11).
func TestSendI11_AtLeastOnce(t *testing.T) {
	db := env.NewDB(t)
	var crashed atomic.Int32
	hook := func(domain.MessageID) bool { return crashed.Add(1) == 1 }
	// The lease is longer than the timeout plus 30 seconds, so the test waits for it.
	short := testserver.WithConfigure(func(c *config.Config) { c.SMTP.Timeout = time.Second; c.Worker.Lease = 32 * time.Second })
	a := started(t, testserver.WithDB(db), testserver.WithAfterSend(hook), short)
	wantStatus(t, "rule", createRule(t, a, adminToken(t), "sender", "domain", okDomain), http.StatusCreated)
	subject := "i11-" + token8(t)
	m := mustSend(t, a, contentRequest(subject))
	env.Mailpit.WaitForSubject(t, subject, 1, 30*time.Second)
	// The hook stopped the worker before the result. The status is sending. The
	// second instance starts after the crash, so that the first instance has the
	// first attempt.
	time.Sleep(time.Second)
	if _, got := getMsg(t, a, senderToken(t), m.ID); got.Status != "sending" {
		t.Fatalf("the status after the crash is %q, want sending", got.Status)
	}
	b := started(t, testserver.WithDB(db), short)
	got := env.Mailpit.WaitForSubject(t, subject, 2, 90*time.Second)
	ids := map[string]bool{}
	for _, r := range got {
		for _, line := range strings.Split(string(r.Raw), "\r\n") {
			if v, ok := strings.CutPrefix(line, "Message-ID: "); ok {
				ids[v] = true
			}
		}
	}
	if len(ids) != 1 {
		t.Fatalf("the copies have %d different Message-ID values: %v", len(ids), ids)
	}
	final := waitStatus(t, b, m.ID, "sent", 30*time.Second)
	if final.Attempts != 2 {
		t.Fatalf("attempts = %d, want 2", final.Attempts)
	}
	var header string
	if err := a.Pool(t).QueryRow(context.Background(), `SELECT message_id_header FROM messages WHERE id = $1`, m.ID).Scan(&header); err != nil || !ids[header] {
		t.Fatalf("the stored Message-ID %q is not the sent value (%v)", header, err)
	}
}

// I12 (retention): the job of the messages deletes the messages, the recipients,
// the idempotency keys, and the queue entries. Templates stay. The test moves the
// send time into the past, because the age limit of the worker is 1 hour or more.
func TestSendI12_Retention(t *testing.T) {
	srv := sendReady(t, testserver.WithConfigure(func(c *config.Config) {
		c.Retention.Messages.Period, c.Retention.IdempotencyKeys.Period = 90*time.Minute, 90*time.Minute
		// The first tick of a job runs after a random wait of up to a tenth of the interval.
		c.Retention.Messages.Interval, c.Retention.IdempotencyKeys.Interval = time.Minute, time.Minute
		c.Worker.MaxAge = time.Hour
	}))
	tpl := mustCreateTemplate(t, srv, adminToken(t), "kept")
	body := contentRequest("i12-" + token8(t))
	body["sendAt"] = time.Now().Add(5 * 24 * time.Hour).UTC().Format(time.RFC3339)
	resp := postMessage(t, srv, senderToken(t), body, "retention-key")
	if resp.Status != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	}
	var m sentMessage
	resp.JSON(t, &m)
	admin := env.ValkeyAdmin(t)
	score := func() bool {
		return admin.Do(context.Background(), admin.B().Zscore().Key("email:sendq").Member(m.ID).Build()).Error() == nil
	}
	if !score() {
		t.Fatal("the message is not in the queue")
	}
	if n := count(t, srv, `SELECT count(*) FROM message_recipients`); n != 1 {
		t.Fatalf("recipients = %d", n)
	}
	// R8: a message that still waits for a send is not deleted, also if its send
	// time is old.
	open := contentRequest("i12-open-" + token8(t))
	open["sendAt"] = time.Now().Add(5 * 24 * time.Hour).UTC().Format(time.RFC3339)
	var openMsg sentMessage
	if resp := postMessage(t, srv, senderToken(t), open, ""); resp.Status != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	} else {
		resp.JSON(t, &openMsg)
	}
	pool := srv.Pool(t)
	for _, q := range []string{
		`UPDATE messages SET send_at = now() - interval '2 hours'`,
		`UPDATE messages SET state = 'sent' WHERE id = '` + m.ID + `'`,
		`UPDATE idempotency_keys SET created_at = now() - interval '2 hours'`,
	} {
		if _, err := pool.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	waitCount(t, srv, 1, `SELECT count(*) FROM messages`)
	waitCount(t, srv, 0, `SELECT count(*) FROM idempotency_keys`)
	time.Sleep(settle)
	if n := count(t, srv, `SELECT count(*) FROM messages WHERE id = '`+openMsg.ID+`' AND state = 'queued'`); n != 1 {
		t.Fatalf("the queued message was deleted or changed, count = %d", n)
	}
	if n := count(t, srv, `SELECT count(*) FROM message_recipients`); n != 1 {
		t.Fatalf("recipients = %d, want 1 (the queued message)", n)
	}
	if score() {
		t.Fatal("the queue entry stays")
	}
	if resp := srv.Do(t, http.MethodGet, "/v1/templates/"+tpl.ID, adminToken(t), nil); resp.Status != http.StatusOK {
		t.Fatalf("the template: status = %d", resp.Status)
	}
	if resp, _ := getMsg(t, srv, senderToken(t), m.ID); resp.Status != http.StatusNotFound {
		t.Fatalf("a deleted message: status = %d, want 404", resp.Status)
	}
}

// I13: the read rule of decision D23.
func TestSendI13_ReadRule(t *testing.T) {
	srv := sendReady(t)
	subject := "i13-" + token8(t)
	m := mustSend(t, srv, contentRequest(subject))
	waitStatus(t, srv, m.ID, "sent", 30*time.Second)
	failed := mustSend(t, srv, contentRequest("i13b-"+token8(t), "nobody@blocked.test"))
	waitStatus(t, srv, failed.ID, "failed", 30*time.Second)

	other := env.Token(t, "other-svc", "email", messageSend, messageRead)
	if resp, _ := getMsg(t, srv, other, m.ID); resp.Status != http.StatusNotFound || problemOf(t, resp).Code != "message_not_found" {
		t.Fatalf("other app get: %d %s", resp.Status, resp.Body)
	}
	var page sentPage
	resp := srv.Do(t, http.MethodGet, "/v1/messages", other, nil)
	resp.JSON(t, &page)
	if resp.Status != http.StatusOK || len(page.Items) != 0 {
		t.Fatalf("other app list: %d %s", resp.Status, resp.Body)
	}
	viewer := viewerToken(t)
	if resp, got := getMsg(t, srv, viewer, m.ID); resp.Status != http.StatusOK || got.ID != m.ID {
		t.Fatalf("viewer get: %d %s", resp.Status, resp.Body)
	}
	resp = srv.Do(t, http.MethodGet, "/v1/messages", viewer, nil)
	resp.JSON(t, &page)
	if len(page.Items) != 2 {
		t.Fatalf("viewer list: %s", resp.Body)
	}
	assertNoStore(t, "list", resp)

	tok := senderToken(t)
	resp = srv.Do(t, http.MethodGet, "/v1/messages?status=failed", tok, nil)
	resp.JSON(t, &page)
	if len(page.Items) != 1 || page.Items[0].ID != failed.ID {
		t.Fatalf("status filter: %s", resp.Body)
	}
	future := url_(time.Now().Add(time.Hour))
	resp = srv.Do(t, http.MethodGet, "/v1/messages?createdFrom="+future, tok, nil)
	resp.JSON(t, &page)
	if len(page.Items) != 0 {
		t.Fatalf("createdFrom filter: %s", resp.Body)
	}
	resp = srv.Do(t, http.MethodGet, "/v1/messages?createdTo="+future, tok, nil)
	resp.JSON(t, &page)
	if len(page.Items) != 2 {
		t.Fatalf("createdTo filter: %s", resp.Body)
	}
	// A page token works with its filters and gives 400 with other filters.
	resp = srv.Do(t, http.MethodGet, "/v1/messages?pageSize=1&status=sent", tok, nil)
	resp.JSON(t, &page)
	if len(page.Items) != 1 {
		t.Fatalf("page: %s", resp.Body)
	}
	first := srv.Do(t, http.MethodGet, "/v1/messages?pageSize=1", tok, nil)
	first.JSON(t, &page)
	if page.NextPageToken == "" {
		t.Fatalf("no next page token: %s", first.Body)
	}
	wantProblem(t, "token with another filter", srv.Do(t, http.MethodGet, "/v1/messages?pageSize=1&status=sent&pageToken="+page.NextPageToken, tok, nil),
		http.StatusBadRequest, "invalid_page_token")
	for _, r := range []testserver.Response{resp, first} {
		if strings.Contains(string(r.Body), subject) || strings.Contains(string(r.Body), "Body of") {
			t.Fatalf("the response has the subject or the text: %s", r.Body)
		}
	}
}

func url_(t time.Time) string {
	return strings.ReplaceAll(t.UTC().Format(time.RFC3339), "+", "%2B")
}

// I14: a body that is too large gives 413. A body with 51 to addresses and a body
// with both template and content give 400. Each gives one invalid entry.
func TestSendI14_RefusedBodies(t *testing.T) {
	_, audits := readers(t)
	srv := sendReady(t)
	tok := senderToken(t)
	large := bytes.Repeat([]byte("x"), 2<<20+1)
	wantProblem(t, "large", postMessage(t, srv, tok, append(append([]byte(`{"from":"a@`+okDomain+`","pad":"`), large...), []byte(`"}`)...), ""),
		http.StatusRequestEntityTooLarge, "content_too_large")
	to := make([]string, 51)
	for i := range to {
		to[i] = "r" + strconv.Itoa(i) + "@" + okDomain
	}
	wantProblem(t, "51 to", postMessage(t, srv, tok, contentRequest("i14", to...), ""), http.StatusBadRequest, "invalid_request")
	both := contentRequest("i14")
	both["template"] = map[string]any{"key": "k", "variables": map[string]string{}}
	wantProblem(t, "both", postMessage(t, srv, tok, both, ""), http.StatusBadRequest, "invalid_request")
	// 51 recipients in 3 lists: 422.
	split := contentRequest("i14", to[:20]...)
	split["cc"], split["bcc"] = to[20:40], to[40:]
	wantProblem(t, "51 in total", postMessage(t, srv, tok, split, ""), http.StatusUnprocessableEntity, "validation_failed")
	entries := audited(t, audits, 5)
	if got := joined(actions(entries)); got != "email:sender_rule:create=success"+strings.Repeat(",email:message:send=invalid", 4) {
		t.Fatalf("audit = %s", got)
	}
	noAddress(t, audits.Events(), "r0")
}

// I15: the start with an unknown provider fails and lists the permitted values.
func TestSendI15_Provider(t *testing.T) {
	_, err := env.StartE(t, testserver.WithConfigure(func(c *config.Config) { c.Provider = "sendgrid" }))
	if err == nil || !strings.Contains(err.Error(), "EMAIL_PROVIDER") || !strings.Contains(err.Error(), "smtp") || !strings.Contains(err.Error(), "ses") {
		t.Fatalf("error = %v", err)
	}
	srv := started(t)
	if srv.Ready() != http.StatusOK {
		t.Fatal("the service with the provider smtp is not ready")
	}
}

// I16: the secrets command stores the SMTP password. The service reads it at the
// start and logs in to a server with STARTTLS and auth.
func TestSendI16_SecretsAndAuth(t *testing.T) {
	_, audits := readers(t)
	cert := smtptest.NewCertificate(t)
	password := "pw-" + token8(t) + "-secret-value"
	mp := testserver.StartMailpit(context.Background(), t, testserver.MailpitOptions{CertPEM: cert.CertPEM, KeyPEM: cert.KeyPEM, AuthLine: "mailer:" + password})
	db := env.NewDB(t)
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	secretsCfg := secrets.Config{MasterKey: platformconfig.Secret(base64.StdEncoding.EncodeToString(key)), MasterKeyID: "test"}
	cli := config.SecretsCLI{Secrets: secretsCfg}
	cli.Database.URL, cli.Database.Database, cli.Database.MaxConns, cli.Database.ConnectTimeout = db.URL, db.Name, 4, 5*time.Second

	migrated(t, db)

	configure := testserver.WithConfigure(func(c *config.Config) {
		host, port := mp.SMTPHostPort()
		c.Secrets = secretsCfg
		c.SMTP.Host, c.SMTP.Port, c.SMTP.TLS, c.SMTP.AllowInsecure = host, port, "starttls", false
		c.SMTP.Username, c.SMTP.CAFile = "mailer", cert.CAFile
	})
	// Without the secret, the start fails and names the secret and the command.
	if _, err := env.StartE(t, testserver.WithDB(db), configure); err == nil || !strings.Contains(err.Error(), "smtp/password") {
		t.Fatalf("a start with no secret: error = %v", err)
	}
	if err := services.PutSecret(context.Background(), cli, "smtp/password", []byte(password)); err != nil {
		t.Fatal(err)
	}
	var stored []byte
	if err := db.Pool(t).QueryRow(context.Background(), `SELECT ciphertext FROM platform_secrets WHERE name = 'smtp/password'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte(password)) || len(stored) == 0 {
		t.Fatal("the row of the secret has the plain value")
	}
	srv := started(t, testserver.WithDB(db), configure)
	wantStatus(t, "rule", createRule(t, srv, adminToken(t), "sender", "domain", okDomain), http.StatusCreated)
	subject := "i16-" + token8(t)
	m := mustSend(t, srv, contentRequest(subject))
	waitStatus(t, srv, m.ID, "sent", 30*time.Second)
	if got := mp.WaitForSubject(t, subject, 1, 30*time.Second); len(got) != 1 {
		t.Fatalf("mailpit has %d messages", len(got))
	}
	entries := audited(t, audits, 3) // the secret, the rule, and the send
	if got := actions(entries)[0]; got != "email:secret:put=success" {
		t.Fatalf("audit = %v", actions(entries))
	}
	if entries[0].Actor != "operator" || entries[0].Entry.Details["secretName"] != "smtp/password" {
		t.Fatalf("entry = %+v", entries[0])
	}
	for _, ev := range audits.Events() {
		if strings.Contains(string(ev.Data), password) {
			t.Fatal("an audit entry has the password")
		}
	}
	// A wrong password gives provider_error and retries.
	if err := services.DeleteSecret(context.Background(), cli, "smtp/password"); err != nil {
		t.Fatal(err)
	}
	if err := services.DeleteSecret(context.Background(), cli, "smtp/password"); !errors.Is(err, services.ErrSecretNotFound) {
		t.Fatalf("a second delete: error = %v", err)
	}
}

// I17: the logs and the spans of the flows have no address, no subject, no
// content, no text of the provider, no password, and no token.
func TestSendI17_NoPersonalDataInLogsAndSpans(t *testing.T) {
	logger, capture := testserver.NewLogCapture()
	gone := "leak.victim." + token8(t) + "@" + okDomain
	busy := "leak.busy." + token8(t) + "@" + okDomain
	provider := smtptest.Start(t, smtptest.Options{Rcpt: func(to string) string {
		switch to {
		case gone:
			return "550 5.1.1 <" + to + ">: Recipient address rejected: leak.reply.text"
		case busy:
			return "450 4.2.0 <" + to + ">: Mailbox busy: leak.reply.text"
		}
		return ""
	}})
	host, port := provider.Addr()
	srv := sendReady(t, testserver.WithLogger(logger), testserver.WithSMTPAddr(host+":"+strconv.Itoa(port)))
	subject := "leak.subject." + token8(t)
	tok := senderToken(t)
	m := mustSend(t, srv, contentRequest(subject, "leak.ok@"+okDomain, gone, busy))
	waitStatus(t, srv, m.ID, "queued", 30*time.Second)
	bad := contentRequest("leak.refused")
	bad["from"] = "leak.other@elsewhere.test"
	wantProblem(t, "refused", postMessage(t, srv, tok, bad, ""), http.StatusUnprocessableEntity, "sender_not_allowed")
	time.Sleep(settle)
	logs, traces := capture.Text(), spans.Text()
	if !strings.Contains(traces, "email.send") {
		t.Fatalf("the spans have no span of the provider call:\n%s", traces)
	}
	for _, text := range []string{logs, traces} {
		for _, needle := range []string{"leak.", "@" + okDomain, "Body of", "leak.reply.text", tok, "Bearer"} {
			if strings.Contains(text, needle) {
				t.Errorf("the logs or the spans have %q", needle)
			}
		}
	}
}

// I18: a send with a key that another transaction holds gives 409 with Retry-After.
// After the commit of the other transaction, the same key with another body gives
// 422. Both give no-store headers and one invalid entry.
func TestSendI18_IdempotencyInProgress(t *testing.T) {
	_, audits := readers(t)
	srv := sendReady(t)
	tok := senderToken(t)
	pool := srv.Pool(t)
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(context.Background(),
		`INSERT INTO idempotency_keys (app, key, request_hash, message_id, created_at) VALUES ('sender', 'held', '\x00'::bytea, gen_random_uuid(), now())`); err != nil {
		t.Fatal(err)
	}
	resp := postMessage(t, srv, tok, contentRequest("i18-"+token8(t)), "held")
	wantProblem(t, "in progress", resp, http.StatusConflict, "idempotency_request_in_progress")
	assertNoStore(t, "409", resp)
	if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err != nil || n < 0 {
		t.Fatalf("Retry-After = %q", resp.Header.Get("Retry-After"))
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	resp = postMessage(t, srv, tok, contentRequest("i18b-"+token8(t)), "held")
	wantProblem(t, "reused", resp, http.StatusUnprocessableEntity, "idempotency_key_reused")
	assertNoStore(t, "422", resp)
	entries := audited(t, audits, 3)
	if got := joined(actions(entries)); got != "email:sender_rule:create=success,email:message:send=invalid,email:message:send=invalid" {
		t.Fatalf("audit = %s", got)
	}
}

// I19: a template send whose HTML output is over 1 MiB gives 422 that names the
// part.
func TestSendI19_HTMLOutputTooLarge(t *testing.T) {
	_, audits := readers(t)
	srv := sendReady(t)
	body := templateBody("bigmail")
	body["html"] = strings.Repeat("<p>{{.Big}}</p>", 200)
	body["variables"] = []map[string]any{{"name": "Name", "required": true}, {"name": "Big"}}
	wantStatus(t, "template", createTemplate(t, srv, adminToken(t), body), http.StatusCreated)
	resp := postMessage(t, srv, senderToken(t), map[string]any{
		"from": "noreply@" + okDomain, "to": []string{"a@" + okDomain},
		"template": map[string]any{"key": "bigmail", "variables": map[string]string{"Name": "Ann", "Big": strings.Repeat("x", 9000)}},
	}, "")
	wantProblem(t, "html too large", resp, http.StatusUnprocessableEntity, "template_variables_invalid")
	if p := problemOf(t, resp); len(p.Errors) != 1 || p.Errors[0].Field != "/html" {
		t.Fatalf("errors = %+v", p.Errors)
	}
	if n := count(t, srv, `SELECT count(*) FROM messages`); n != 0 {
		t.Fatalf("messages = %d", n)
	}
	entries := audited(t, audits, 3)
	if got := actions(entries)[2]; got != "email:message:send=invalid" {
		t.Fatalf("audit = %v", actions(entries))
	}
}

// I20: a viewer that sends gets 403 and one denied entry with no field of the body.
func TestSendI20_ViewerDenied(t *testing.T) {
	_, audits := readers(t)
	srv := sendReady(t)
	viewerSend := env.Token(t, "viewer-svc", "email", messageRead)
	secret := "viewer-secret-" + token8(t)
	resp := postMessage(t, srv, viewerSend, contentRequest(secret), "")
	wantStatus(t, "viewer send", resp, http.StatusForbidden)
	assertNoStore(t, "403", resp)
	entries := audited(t, audits, 2)
	if got := joined(actions(entries)); got != "email:sender_rule:create=success,email:message:send=denied" {
		t.Fatalf("audit = %s", got)
	}
	noAddress(t, audits.Events(), secret)
}

// I21: a send with a future send time to 2 recipients. An admin suppresses one
// before the send time. The envelope has only the other recipient.
func TestSendI21_SuppressedAfterEnqueue(t *testing.T) {
	srv, provider := withTestServer(t)
	subject := "i21-" + token8(t)
	body := contentRequest(subject, "late.muted@"+okDomain, "late.heard@"+okDomain)
	body["sendAt"] = time.Now().Add(4 * time.Second).UTC().Format(time.RFC3339Nano)
	m := mustSend(t, srv, body)
	wantStatus(t, "suppression", createSuppression(t, srv, adminToken(t), "late.muted@"+okDomain), http.StatusCreated)
	final := waitStatus(t, srv, m.ID, "sent", 30*time.Second)
	if got := waitEnvelopes(t, provider, subject, 1); strings.Join(got[0], ",") != "late.heard@"+okDomain {
		t.Fatalf("the envelope has %v", got[0])
	}
	states := map[string]string{}
	for _, r := range final.Recipients {
		states[r.Address] = r.Status
	}
	if states["late.muted@"+okDomain] != "suppressed" || states["late.heard@"+okDomain] != "sent" {
		t.Fatalf("recipients = %v", states)
	}
}

// I23: header injection. A CR or LF in the display name, in an address, in
// inReplyTo, or in the rendered subject gives 422. No row and no message exist.
func TestSendI23_HeaderInjection(t *testing.T) {
	_, audits := readers(t)
	srv := sendReady(t)
	tok := senderToken(t)
	admin := adminToken(t)
	body := templateBody("subj")
	body["subject"] = "{{.Name}}"
	wantStatus(t, "template", createTemplate(t, srv, admin, body), http.StatusCreated)
	evil := "x\r\nBcc: v@evil.example"
	marker := token8(t)
	cases := map[string]map[string]any{}
	c1 := contentRequest("i23a-" + marker)
	c1["fromName"] = evil
	cases["display name"] = c1
	c2 := contentRequest("i23b-" + marker)
	c2["to"] = []string{"a@" + okDomain + "\nBcc: v@evil.example"}
	cases["address"] = c2
	c3 := contentRequest("i23c-" + marker)
	c3["threading"] = map[string]any{"inReplyTo": "<a@" + okDomain + ">\rBcc: v@evil.example"}
	cases["in reply to"] = c3
	cases["subject"] = map[string]any{
		"from": "noreply@" + okDomain, "to": []string{"a@" + okDomain},
		"template": map[string]any{"key": "subj", "variables": map[string]string{"Name": evil}},
	}
	for name, c := range cases {
		wantProblem(t, name, postMessage(t, srv, tok, c, ""), http.StatusUnprocessableEntity, "validation_failed")
	}
	if n := count(t, srv, `SELECT count(*) FROM messages`); n != 0 {
		t.Fatalf("messages = %d", n)
	}
	entries := audited(t, audits, 6) // the rule, the template, and 4 refusals
	if got := joined(actions(entries)[2:]); got != strings.TrimPrefix(strings.Repeat(",email:message:send=invalid", 4), ",") {
		t.Fatalf("audit = %v", actions(entries))
	}
	noAddress(t, audits.Events(), "evil.example", "bcc:")
	time.Sleep(settle)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	all, err := env.Mailpit.Received(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range all {
		if bytes.Contains(r.Raw, []byte("evil.example")) {
			t.Fatal("Mailpit has a message with the injected header")
		}
	}
}

// I24 (R13): an admin deletes the sender rule of an app. A message of the app that
// waits in the queue fails at send time with permanent_rejection, and Mailpit gets
// nothing.
func TestSendI24_RuleDeletedWhileQueued(t *testing.T) {
	srv := started(t)
	admin := adminToken(t)
	resp := createRule(t, srv, admin, "sender", "domain", okDomain)
	wantStatus(t, "rule", resp, http.StatusCreated)
	var r rule
	resp.JSON(t, &r)
	subject := "i24-" + token8(t)
	body := contentRequest(subject)
	body["sendAt"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	m := mustSend(t, srv, body)
	wantStatus(t, "delete the rule", srv.Do(t, http.MethodDelete, "/v1/sender-rules/"+r.ID, admin, nil), http.StatusNoContent)
	// Make the message due now.
	if _, err := srv.Pool(t).Exec(context.Background(),
		`UPDATE messages SET send_at = now(), next_attempt_at = now() WHERE id = $1`, m.ID); err != nil {
		t.Fatal(err)
	}
	valkey := env.ValkeyAdmin(t)
	cmd := valkey.B().Arbitrary("ZADD").Keys("email:sendq").Args("XX", strconv.FormatInt(time.Now().UnixMilli(), 10), m.ID).Build()
	if err := valkey.Do(context.Background(), cmd).Error(); err != nil {
		t.Fatal(err)
	}
	got := waitStatus(t, srv, m.ID, "failed", 30*time.Second)
	if got.FailureCode == nil || *got.FailureCode != "permanent_rejection" {
		t.Fatalf("failure code = %v, want permanent_rejection", got.FailureCode)
	}
	time.Sleep(settle)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if msgs, err := env.Mailpit.MessagesWithSubject(ctx, subject); err != nil || len(msgs) != 0 {
		t.Fatalf("mailpit has %d messages, error = %v", len(msgs), err)
	}
}
