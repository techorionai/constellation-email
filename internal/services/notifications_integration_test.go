//go:build integration

package services_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/retention"

	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/providernotices/noticestest"
	"github.com/techorionai/constellation-email/resources/test/snstest"
	"github.com/techorionai/constellation-email/resources/test/testserver"
)

const notifyURLPath = "/v1/provider-notifications/ses"

var (
	miniOnce sync.Once
	miniStk  *testserver.MiniStack
	miniErr  error
)

// miniStack returns the MiniStack emulator that all tests of the package share.
// The first call starts it. TestMain stops it.
func miniStack(t *testing.T) *testserver.MiniStack {
	t.Helper()
	miniOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		miniStk, miniErr = testserver.NewStandaloneMiniStack(ctx)
	})
	if miniErr != nil {
		t.Fatalf("the SES emulator does not start: %v", miniErr)
	}
	return miniStk
}

func closeMiniStack() {
	if miniStk != nil {
		miniStk.Close()
	}
}

// sesService is a service with the provider ses, the SES emulator, and the test SNS
// publisher.
type sesService struct {
	srv *testserver.Server
	sns *snstest.Server
}

func startSES(t *testing.T, opts ...testserver.Option) *sesService {
	t.Helper()
	ms := miniStack(t)
	pub := snstest.New(t)
	srv := sendReady(t, append([]testserver.Option{testserver.WithSES(ms.Endpoint(), pub)}, opts...)...)
	return &sesService{srv: srv, sns: pub}
}

// providerID sends a message and returns it with the provider message ID.
func (s *sesService) send(t *testing.T, to ...string) (sentMessage, string) {
	t.Helper()
	m := mustSend(t, s.srv, contentRequest("ses-"+token8(t), to...))
	waitStatus(t, s.srv, m.ID, "sent", 30*time.Second)
	var id string
	if err := s.srv.Pool(t).QueryRow(context.Background(),
		`SELECT provider_message_id FROM messages WHERE id = $1 AND provider = 'ses'`, m.ID).Scan(&id); err != nil || id == "" {
		t.Fatalf("the provider message ID of %s: %q, %v", m.ID, id, err)
	}
	return m, id
}

// notification makes the body of a signed SNS message with an SES payload.
func (s *sesService) notification(form snstest.Form, snsID string, e noticestest.Event) []byte {
	now := time.Now()
	return s.sns.Default.Sign(snstest.Notification(snsID, snstest.SESPayload(form, e, now), now))
}

func (s *sesService) post(t *testing.T, path, contentType string, body []byte) testserver.Response {
	t.Helper()
	return postTo(t, s.srv.PublicURL+path, contentType, body)
}

// postTo sends a POST with the content type to the URL. It sends no token.
func postTo(t *testing.T, url, contentType string, body []byte) testserver.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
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

func (s *sesService) notify(t *testing.T, body []byte) testserver.Response {
	t.Helper()
	return s.post(t, notifyURLPath, "text/plain; charset=UTF-8", body)
}

func recipientStatus(t *testing.T, srv *testserver.Server, id, address string) string {
	t.Helper()
	_, m := getMsg(t, srv, senderToken(t), id)
	for _, r := range m.Recipients {
		if strings.EqualFold(r.Address, address) {
			return r.Status
		}
	}
	t.Fatalf("the message %s has no recipient %s", id, address)
	return ""
}

func ev(kind domain.DeliveryKind, bounce, providerID string, to ...string) noticestest.Event {
	e := noticestest.Event{ProviderMessageID: providerID, Kind: kind, BounceType: bounce, Secret: "SECRET-SUBJECT-" + secretToken()}
	for _, a := range to {
		e.Recipients = append(e.Recipients, domain.Address(a))
	}
	return e
}

// I2: a signed subscription confirmation gives 204. The test server receives one
// GET of the SubscribeURL.
func TestNotifyI2_SubscriptionConfirmation(t *testing.T) {
	s := startSES(t)
	now := time.Now()
	body := s.sns.Default.Sign(snstest.Subscription("sub-"+token8(t), snstest.ConfirmURL(), now))
	if resp := s.notify(t, body); resp.Status != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	}
	if n := s.sns.CountRequests("/?Action=ConfirmSubscription"); n != 1 {
		t.Fatalf("the test server got %d confirmation requests, want 1: %v", n, s.sns.Requests())
	}
}

// I3: a send with the provider ses goes to the emulator. A signed delivery
// notification for its message ID gives 204 and the recipient status delivered.
// One event delivered exists.
func TestNotifyI3_Delivered(t *testing.T) {
	events, _ := readers(t)
	s := startSES(t)
	m, pid := s.send(t, "a@"+okDomain, "b@"+okDomain)
	if got := recipientStatus(t, s.srv, m.ID, "a@"+okDomain); got != "sent" {
		t.Fatalf("recipient status = %s, want sent", got)
	}
	resp := s.notify(t, s.notification(snstest.FormIdentity, "sns-"+token8(t), ev(domain.DeliveryDelivered, "", pid, "a@"+okDomain, "b@"+okDomain)))
	if resp.Status != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	}
	assertNoStore(t, "204", resp)
	for _, a := range []string{"a@" + okDomain, "b@" + okDomain} {
		if got := recipientStatus(t, s.srv, m.ID, a); got != "delivered" {
			t.Errorf("%s: status = %s, want delivered", a, got)
		}
	}
	final := waitStatus(t, s.srv, m.ID, "sent", 5*time.Second)
	if final.Status != "sent" {
		t.Errorf("the message status = %s, want sent", final.Status)
	}
	evs := events.WaitEvents(2)
	if countType(evs, domain.EventMessageDelivered) != 1 || countType(evs, domain.EventMessageSent) != 1 {
		t.Fatalf("events = %v", eventTypes(evs))
	}
}

// I4: a signed permanent bounce gives the status bounced, one suppression with
// the reason bounce, and one audit entry with no address. A new send to the same
// address gives the state suppressed.
func TestNotifyI4_PermanentBounce(t *testing.T) {
	_, audits := readers(t)
	s := startSES(t)
	addr := "bounce." + token8(t) + "@" + okDomain
	m, pid := s.send(t, addr)
	resp := s.notify(t, s.notification(snstest.FormEventPublishing, "sns-"+token8(t), ev(domain.DeliveryBounced, domain.BouncePermanent, pid, addr)))
	if resp.Status != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	}
	if got := recipientStatus(t, s.srv, m.ID, addr); got != "bounced" {
		t.Fatalf("status = %s, want bounced", got)
	}
	if n := count(t, s.srv, `SELECT count(*) FROM suppressions WHERE reason = 'bounce' AND address_lower = lower($1)`, addr); n != 1 {
		t.Fatalf("suppressions = %d, want 1", n)
	}
	entries := audited(t, audits, 4) // the rule, the send, the suppression, and the notification
	var sup, rec int
	for _, e := range entries {
		switch e.Entry.Action {
		case "email:suppression:create":
			sup++
			if e.Entry.Details["source"] != "provider_notification" {
				t.Errorf("suppression entry = %+v", e.Entry)
			}
		case "email:provider_notification:receive":
			rec++
		}
	}
	if sup != 1 || rec != 1 {
		t.Fatalf("audit = %v", actions(entries))
	}
	noAddress(t, audits.Events(), "bounce.")

	again := mustSend(t, s.srv, contentRequest("ses-again-"+token8(t), addr))
	waitStatus(t, s.srv, again.ID, "suppressed", 30*time.Second)
}

// I5: a signed complaint gives the status complained and one suppression with the
// reason complaint.
func TestNotifyI5_Complaint(t *testing.T) {
	s := startSES(t)
	addr := "complaint." + token8(t) + "@" + okDomain
	m, pid := s.send(t, addr)
	if resp := s.notify(t, s.notification(snstest.FormIdentity, "sns-"+token8(t), ev(domain.DeliveryComplained, "", pid, addr))); resp.Status != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	}
	if got := recipientStatus(t, s.srv, m.ID, addr); got != "complained" {
		t.Fatalf("status = %s, want complained", got)
	}
	if n := count(t, s.srv, `SELECT count(*) FROM suppressions WHERE reason = 'complaint' AND address_lower = lower($1)`, addr); n != 1 {
		t.Fatalf("suppressions = %d, want 1", n)
	}
}

// I6: the same notification 2 times gives 204 each time and one event. The same SES
// event in the 2 forms with 2 SNS IDs gives 204 each time and one event.
func TestNotifyI6_Duplicates(t *testing.T) {
	events, _ := readers(t)
	s := startSES(t)
	m, pid := s.send(t, "a@"+okDomain)
	e := ev(domain.DeliveryDelivered, "", pid, "a@"+okDomain)
	body := s.notification(snstest.FormIdentity, "sns-"+token8(t), e)
	for range 2 {
		if resp := s.notify(t, body); resp.Status != http.StatusNoContent {
			t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
		}
	}
	m2, pid2 := s.send(t, "c@"+okDomain)
	e2 := ev(domain.DeliveryDelivered, "", pid2, "c@"+okDomain)
	for i, form := range []snstest.Form{snstest.FormIdentity, snstest.FormEventPublishing} {
		if resp := s.notify(t, s.notification(form, "sns2-"+token8(t)+string(rune('a'+i)), e2)); resp.Status != http.StatusNoContent {
			t.Fatalf("form %d: status = %d, body = %s", form, resp.Status, resp.Body)
		}
	}
	for _, id := range []string{m.ID, m2.ID} {
		if got := recipientStatus(t, s.srv, id, map[string]string{m.ID: "a@" + okDomain, m2.ID: "c@" + okDomain}[id]); got != "delivered" {
			t.Errorf("message %s: status = %s", id, got)
		}
	}
	evs := events.Settle(settle)
	if n := countType(evs, domain.EventMessageDelivered); n != 2 {
		t.Fatalf("delivered events = %d, want 2 (one for each case): %v", n, eventTypes(evs))
	}
}

// I7: a notification for a message that the retention job deleted gives 204 and no
// change.
func TestNotifyI7_DeletedMessage(t *testing.T) {
	events, _ := readers(t)
	s := startSES(t)
	m, pid := s.send(t, "a@"+okDomain)
	if _, err := s.srv.Pool(t).Exec(context.Background(), `DELETE FROM messages WHERE id = $1`, m.ID); err != nil {
		t.Fatal(err)
	}
	if resp := s.notify(t, s.notification(snstest.FormIdentity, "sns-"+token8(t), ev(domain.DeliveryBounced, domain.BouncePermanent, pid, "a@"+okDomain))); resp.Status != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	}
	if n := count(t, s.srv, `SELECT count(*) FROM suppressions`); n != 0 {
		t.Errorf("suppressions = %d, want 0", n)
	}
	evs := events.Settle(settle)
	if n := countType(evs, domain.EventMessageBounced); n != 0 {
		t.Errorf("bounced events = %d, want 0", n)
	}
}

// I8: the checks of the route.
func TestNotifyI8_RouteChecks(t *testing.T) {
	s := startSES(t)
	_, pid := s.send(t, "a@"+okDomain)
	good := func() []byte {
		return s.notification(snstest.FormIdentity, "sns-"+token8(t), ev(domain.DeliveryDelivered, "", pid, "a@"+okDomain))
	}
	bad := bytes.Replace(good(), []byte(`"Signature":"`), []byte(`"Signature":"AAAA`), 1)
	resp := s.notify(t, bad)
	if resp.Status != http.StatusForbidden || resp.Code(t) != "notification_refused" {
		t.Errorf("bad signature: status = %d, body = %s", resp.Status, resp.Body)
	}
	assertNoStore(t, "403", resp)
	if resp := s.post(t, notifyURLPath, "text/plain; charset=UTF-8", good()); resp.Status != http.StatusNoContent {
		t.Errorf("text/plain with a charset: status = %d, body = %s", resp.Status, resp.Body)
	}
	resp = s.post(t, notifyURLPath, "application/json", good())
	if resp.Status != http.StatusBadRequest || resp.Code(t) != "invalid_notification" {
		t.Errorf("application/json: status = %d, body = %s", resp.Status, resp.Body)
	}
	resp = s.post(t, notifyURLPath, "text/plain", bytes.Repeat([]byte("a"), 512<<10+1))
	if resp.Status != http.StatusRequestEntityTooLarge || resp.Code(t) != "content_too_large" {
		t.Errorf("512 KiB plus 1 byte: status = %d, body = %.100s", resp.Status, resp.Body)
	}
	// The contract gives the same 403 for a key that the configuration does not have.
	resp = s.post(t, "/v1/provider-notifications/smtp", "text/plain", good())
	if resp.Status != http.StatusForbidden || resp.Code(t) != "notification_refused" {
		t.Errorf("provider smtp: status = %d, body = %s", resp.Status, resp.Body)
	}
	// An unknown topic is refused.
	now := time.Now()
	other := snstest.Notification("sns-x-"+token8(t), "{}", now)
	other.TopicARN = "arn:aws:sns:us-east-1:123456789012:other"
	if resp := s.notify(t, s.sns.Default.Sign(other)); resp.Status != http.StatusForbidden {
		t.Errorf("unknown topic: status = %d", resp.Status)
	}
}

// I9: the service starts with EMAIL_PROVIDER=ses and the emulator, and with
// EMAIL_PROVIDER=smtp and Mailpit. The SMTP provider has no decoder.
func TestNotifyI9_StartWithEachProvider(t *testing.T) {
	s := startSES(t)
	if code := s.srv.Ready(); code != http.StatusOK {
		t.Fatalf("ses: /readyz = %d", code)
	}
	smtp := started(t)
	if code := smtp.Ready(); code != http.StatusOK {
		t.Fatalf("smtp: /readyz = %d", code)
	}
	body := s.notification(snstest.FormIdentity, "sns-"+token8(t), ev(domain.DeliveryDelivered, "", "x", "a@"+okDomain))
	resp := postTo(t, smtp.PublicURL+notifyURLPath, "text/plain", body)
	if resp.Status != http.StatusForbidden {
		t.Errorf("a notification for the provider smtp: status = %d, want 403", resp.Status)
	}
}

// I10: the retention job deletes the IDs of the notifications.
func TestNotifyI10_Retention(t *testing.T) {
	srv := started(t, testserver.WithConfigure(func(c *config.Config) {
		c.Retention.ProviderNotifications = retention.Config{Interval: time.Minute, Period: time.Second, BatchSize: retention.DefaultBatchSize}
	}))
	pool := srv.Pool(t)
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO provider_notifications (provider, notification_id, received_at) VALUES ('ses', 'old-1', now() - interval '1 hour'), ('ses', 'old-2', now() - interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	waitCountWithin(t, 3*time.Minute, srv, 0, `SELECT count(*) FROM provider_notifications`)
}

// I11: the logs and the spans of I1 to I8 have no address, no subject, no
// signature, no certificate, no SES error text, and no secret. The send of a
// message that SES rejects has an address in the SES error text.
func TestNotifyI11_NoPersonalDataInLogsAndSpans(t *testing.T) {
	logger, capture := testserver.NewLogCapture()
	s := startSES(t, testserver.WithLogger(logger))
	// A message from an identity that the emulator does not know: the SES error text
	// has the address.
	const unknown = "stranger.i11@unverified.test"
	if resp := createRule(t, s.srv, adminToken(t), "sender", "domain", "unverified.test"); resp.Status != http.StatusCreated {
		t.Fatalf("rule: status = %d, body = %s", resp.Status, resp.Body)
	}
	rejected := mustSend(t, s.srv, map[string]any{
		"from": unknown, "to": []string{"a@" + okDomain}, "content": map[string]any{"subject": "i11-rej-" + token8(t), "text": "x"},
	})
	waitStatus(t, s.srv, rejected.ID, "failed", 30*time.Second)

	m, pid := s.send(t, "a@"+okDomain)
	e := ev(domain.DeliveryBounced, domain.BouncePermanent, pid, "a@"+okDomain)
	body := s.notification(snstest.FormIdentity, "sns-"+token8(t), e)
	if resp := s.notify(t, body); resp.Status != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	}
	bad := bytes.Replace(body, []byte(`"Signature":"`), []byte(`"Signature":"AAAA`), 1)
	if resp := s.notify(t, bad); resp.Status != http.StatusForbidden {
		t.Fatalf("bad signature: status = %d", resp.Status)
	}
	_ = m
	time.Sleep(settle)
	var sig string
	if i := bytes.Index(body, []byte(`"Signature":"`)); i >= 0 {
		sig = string(body[i+len(`"Signature":"`) : i+len(`"Signature":"`)+40])
	}
	needles := []string{unknown, "stranger.i11", "not verified", "a@" + okDomain, e.Secret, sig, "BEGIN CERTIFICATE", "SimpleNotificationService-"}
	for name, text := range map[string]string{"logs": capture.Text(), "spans": spans.Text()} {
		for _, n := range needles {
			if n != "" && strings.Contains(text, n) {
				t.Errorf("the %s have %q", name, n)
			}
		}
	}
}

// secretToken returns a random text for the subject of a test notification.
func secretToken() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
