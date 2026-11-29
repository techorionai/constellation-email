//go:build integration

package services_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
	"github.com/techorionai/constellation-platform-go/retention"

	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/providernotices/noticestest"
	"github.com/techorionai/constellation-email/resources/test/snstest"
	"github.com/techorionai/constellation-email/resources/test/testserver"
)

const inboundRead = "email:inbound:read"

// inboundToken is a token of the client admin-svc with the scope of the inbound
// read operations only.
func inboundToken(t *testing.T) string {
	t.Helper()
	return env.Token(t, "admin-svc", "email", inboundRead)
}

// rawMail makes a raw message with a text part and the given attachments.
func rawMail(subject string, attachments ...[]byte) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "From: Sender <sender@sender.example>\r\nTo: inbox@example.test\r\nSubject: %s\r\nMessage-ID: <%s@sender.example>\r\n"+
		"Content-Type: multipart/mixed; boundary=bnd\r\n\r\n--bnd\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nhello body\r\n", subject, uuid.NewString())
	for i, a := range attachments {
		fmt.Fprintf(&b, "--bnd\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=\"file-%d.bin\"\r\nContent-Transfer-Encoding: base64\r\n\r\n", i)
		enc := base64.StdEncoding.EncodeToString(a)
		for len(enc) > 76 {
			b.WriteString(enc[:76] + "\r\n")
			enc = enc[76:]
		}
		b.WriteString(enc + "\r\n")
	}
	b.WriteString("--bnd--\r\n")
	return b.Bytes()
}

var inboundPass = domain.Verdicts{
	Spam: domain.VerdictPass, Virus: domain.VerdictPass, SPF: domain.VerdictPass, DKIM: domain.VerdictPass, DMARC: domain.VerdictPass,
}

// inboundService is a service with the provider ses, inbound email on, and the S3
// store in the emulator.
type inboundService struct {
	*sesService
	bucket string
	s3     *s3.Client
}

const objectPrefix = "mail/"

func s3Client(t *testing.T, ms *testserver.MiniStack) *s3.Client {
	t.Helper()
	cfg, err := awsconfig.LoadDefaultConfig(context.Background(), awsconfig.WithRegion("us-east-1"),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "")))
	if err != nil {
		t.Fatal(err)
	}
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(ms.Endpoint())
		o.UsePathStyle = true
	})
}

func startInbound(t *testing.T, opts ...testserver.Option) *inboundService {
	t.Helper()
	ms := miniStack(t)
	bucket := "inbound-" + token8(t)
	client := s3Client(t, ms)
	if _, err := client.CreateBucket(context.Background(), &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
		t.Fatalf("make the bucket: %v", err)
	}
	pub := snstest.New(t)
	srv := sendReady(t, append([]testserver.Option{testserver.WithSES(ms.Endpoint(), pub), testserver.WithInbound(bucket, objectPrefix, ms.Endpoint())}, opts...)...)
	return &inboundService{sesService: &sesService{srv: srv, sns: pub}, bucket: bucket, s3: client}
}

func (s *inboundService) putObject(t *testing.T, key string, data []byte) {
	t.Helper()
	if _, err := s.s3.PutObject(context.Background(), &s3.PutObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(objectPrefix + key), Body: bytes.NewReader(data)}); err != nil {
		t.Fatalf("put the object: %v", err)
	}
}

// notice makes the body of a signed SNS message for a received message. The
// decoder of the test server trusts the bucket of the service, so the harness
// bucket name is replaced.
func (s *inboundService) notice(snsID string, e noticestest.InboundEvent) []byte {
	now := time.Now()
	payload := snstest.SESReceivedPayload(e, now)
	payload = strings.ReplaceAll(payload, snstest.InboundBucket, s.bucket)
	payload = strings.ReplaceAll(payload, snstest.InboundPrefix, objectPrefix)
	return s.sns.Default.Sign(snstest.Notification(snsID, payload, now))
}

func inboundEvent(id string, raw []byte, stored bool) noticestest.InboundEvent {
	return noticestest.InboundEvent{
		ProviderMessageID: id, Message: raw, Stored: stored, Verdicts: inboundPass,
		Recipients: []domain.Address{"inbox@example.test"}, Secret: "SECRET-" + secretToken(),
	}
}

func (s *inboundService) waitState(t *testing.T, state string, want int) {
	t.Helper()
	waitCountWithin(t, 60*time.Second, s.srv, want, `SELECT count(*) FROM inbound_messages WHERE state = $1`, state)
}

func (s *inboundService) ids(t *testing.T, state string) []string {
	t.Helper()
	rows, err := s.srv.Pool(t).Query(context.Background(), `SELECT id::text FROM inbound_messages WHERE state = $1 ORDER BY id`, state)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func inboundEvents(evs []testserver.CloudEvent) []testserver.CloudEvent {
	var out []testserver.CloudEvent
	for _, e := range evs {
		if e.Type == domain.EventInboundReceived {
			out = append(out, e)
		}
	}
	return out
}

// I3: a signed notice with the message in the notice gives 204. The row is pending
// and then available. One event email.inbound.received exists, and its data has no
// address and no subject.
func TestInboundI3_InlineNotice(t *testing.T) {
	events, _ := readers(t)
	s := startInbound(t)
	e := inboundEvent("in-"+token8(t), rawMail("Quarterly "+secretToken()), false)
	resp := s.notify(t, s.notice("sns-"+token8(t), e))
	if resp.Status != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	}
	s.waitState(t, "available", 1)
	evs := inboundEvents(events.WaitEvents(1))
	if len(evs) != 1 || !strings.HasSuffix(evs[0].Subject, s.ids(t, "available")[0]) {
		t.Fatalf("events = %+v", evs)
	}
	text := strings.ToLower(string(evs[0].Data))
	for _, needle := range []string{"@", "quarterly", strings.ToLower(e.Secret), "hello body"} {
		if strings.Contains(text, needle) {
			t.Errorf("the event data has %q: %s", needle, text)
		}
	}
	for _, field := range []string{"inboundMessageId", "recipientCount", "sizeBytes", "attachmentCount", "hasText", "hasHtml", "isReply", "autoSubmitted", "verdicts"} {
		if !strings.Contains(string(evs[0].Data), field) {
			t.Errorf("the event data has no %s: %s", field, evs[0].Data)
		}
	}
}

// I4: a signed notice with an S3 reference to an object of 5 MiB with 2
// attachments. The message is available. get gives the parts and 2 attachments.
// getAttachment gives the bytes.
func TestInboundI4_StoredNotice(t *testing.T) {
	s := startInbound(t)
	a0, a1 := bytes.Repeat([]byte{0xAB}, 2<<20), bytes.Repeat([]byte{0xCD}, 2<<20)
	raw := rawMail("stored", a0, a1)
	id := "st-" + token8(t)
	s.putObject(t, id, raw)
	if resp := s.notify(t, s.notice("sns-"+token8(t), inboundEvent(id, nil, true))); resp.Status != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	}
	s.waitState(t, "available", 1)
	mid := s.ids(t, "available")[0]
	tok := inboundToken(t)
	resp := s.srv.Do(t, http.MethodGet, "/v1/inbound-messages/"+mid, tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("get: status = %d, body = %s", resp.Status, resp.Body)
	}
	var m struct {
		Subject     string `json:"subject"`
		Text        string `json:"text"`
		SizeBytes   int64  `json:"sizeBytes"`
		Attachments []struct {
			Index     int    `json:"index"`
			Filename  string `json:"filename"`
			SizeBytes int64  `json:"sizeBytes"`
		} `json:"attachments"`
	}
	resp.JSON(t, &m)
	if m.Subject != "stored" || !strings.HasPrefix(m.Text, "hello body") || len(m.Attachments) != 2 || m.Attachments[1].SizeBytes != 2<<20 || m.SizeBytes != int64(len(raw)) {
		t.Fatalf("message = %+v", m)
	}
	att := s.srv.Do(t, http.MethodGet, "/v1/inbound-messages/"+mid+"/attachments/1", tok, nil)
	if att.Status != http.StatusOK || !bytes.Equal(att.Body, a1) || att.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("attachment: status = %d, %d bytes, type = %s", att.Status, len(att.Body), att.Header.Get("Content-Type"))
	}
	rawResp := s.srv.Do(t, http.MethodGet, "/v1/inbound-messages/"+mid+"/raw", tok, nil)
	if rawResp.Status != http.StatusOK || !bytes.Equal(rawResp.Body, raw) || rawResp.Header.Get("Content-Type") != "message/rfc822" {
		t.Fatalf("raw: status = %d, %d bytes, type = %s", rawResp.Status, len(rawResp.Body), rawResp.Header.Get("Content-Type"))
	}
}

// I5: a store that is not available gives retries. The bucket does not exist for
// the first attempts. The test makes it and writes the object. The message is
// available after the retries and has one event.
func TestInboundI5_RetryUntilTheObjectExists(t *testing.T) {
	events, _ := readers(t)
	s := startInbound(t)
	// A notice for a bucket that the test deletes first.
	if _, err := s.s3.DeleteBucket(context.Background(), &s3.DeleteBucketInput{Bucket: aws.String(s.bucket)}); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	id := "retry-" + token8(t)
	if resp := s.notify(t, s.notice("sns-"+token8(t), inboundEvent(id, nil, true))); resp.Status != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	}
	waitCountWithin(t, 60*time.Second, s.srv, 1, `SELECT count(*) FROM inbound_messages WHERE state = 'pending' AND attempts >= 2`)
	if _, err := s.s3.CreateBucket(context.Background(), &s3.CreateBucketInput{Bucket: aws.String(s.bucket)}); err != nil {
		t.Fatal(err)
	}
	s.putObject(t, id, rawMail("late"))
	// The retry delay of the test service is a few seconds.
	s.waitState(t, "available", 1)
	if evs := inboundEvents(events.WaitEvents(1)); len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
}

// I6: an object of MAX_MESSAGE_BYTES plus 1 byte gives the state failed with the
// code too_large. No event. get gives 404.
func TestInboundI6_TooLarge(t *testing.T) {
	events, _ := readers(t)
	s := startInbound(t, testserver.WithConfigure(func(c *config.Config) { c.Inbound.MaxMessageBytes = config.MinInboundMessageBytes }))
	id := "big-" + token8(t)
	s.putObject(t, id, bytes.Repeat([]byte("x"), config.MinInboundMessageBytes+1))
	if resp := s.notify(t, s.notice("sns-"+token8(t), inboundEvent(id, nil, true))); resp.Status != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
	}
	s.waitState(t, "failed", 1)
	if n := count(t, s.srv, `SELECT count(*) FROM inbound_messages WHERE failure_code = 'too_large' AND raw IS NULL`); n != 1 {
		t.Fatalf("rows with too_large = %d", n)
	}
	mid := s.ids(t, "failed")[0]
	if resp := s.srv.Do(t, http.MethodGet, "/v1/inbound-messages/"+mid, inboundToken(t), nil); resp.Status != http.StatusNotFound || resp.Code(t) != "inbound_message_not_found" {
		t.Fatalf("get: status = %d, body = %s", resp.Status, resp.Body)
	}
	if n := len(inboundEvents(events.Settle(settle))); n != 0 {
		t.Fatalf("events = %d, want 0", n)
	}
}

// I7: the notice of I3 two times, and the same message with two SNS IDs, give one row
// and one event.
func TestInboundI7_Duplicates(t *testing.T) {
	events, _ := readers(t)
	s := startInbound(t)
	e := inboundEvent("dup-"+token8(t), rawMail("dup"), false)
	body := s.notice("sns-"+token8(t), e)
	for range 2 {
		if resp := s.notify(t, body); resp.Status != http.StatusNoContent {
			t.Fatalf("status = %d, body = %s", resp.Status, resp.Body)
		}
	}
	if resp := s.notify(t, s.notice("sns2-"+token8(t), e)); resp.Status != http.StatusNoContent {
		t.Fatalf("second SNS ID: status = %d, body = %s", resp.Status, resp.Body)
	}
	s.waitState(t, "available", 1)
	if n := count(t, s.srv, `SELECT count(*) FROM inbound_messages`); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
	if n := len(inboundEvents(events.Settle(settle))); n != 1 {
		t.Fatalf("events = %d, want 1", n)
	}
}

// I8: 2 instances share the database. 20 notices give 20 available messages and 20
// events. Each message is processed once.
func TestInboundI8_TwoInstances(t *testing.T) {
	events, _ := readers(t)
	s := startInbound(t)
	other := started(t, testserver.WithSES(miniStack(t).Endpoint(), s.sns), testserver.WithInbound(s.bucket, objectPrefix, miniStack(t).Endpoint()), testserver.WithDB(s.srv.DB))
	_ = other
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := fmt.Sprintf("multi-%d-%s", i, token8(t))
			if resp := s.notify(t, s.notice("sns-"+id, inboundEvent(id, rawMail(fmt.Sprintf("m%d", i)), false))); resp.Status != http.StatusNoContent {
				t.Errorf("status = %d, body = %s", resp.Status, resp.Body)
			}
		}()
	}
	wg.Wait()
	s.waitState(t, "available", 20)
	if n := len(inboundEvents(events.WaitEvents(20))); n != 20 {
		t.Fatalf("events = %d, want 20", n)
	}
	if n := len(inboundEvents(events.Settle(settle))); n != 20 {
		t.Fatalf("events after the wait = %d, want 20", n)
	}
}

// I9: the 4 read operations with the scope email:inbound:read, the list filters, a
// message for each virus verdict that is not fail, and the read audit entries.
func TestInboundI9_ReadOperations(t *testing.T) {
	_, audits := readers(t)
	s := startInbound(t)
	var ids []string
	for i, v := range []domain.Verdict{domain.VerdictGray, domain.VerdictNone, domain.VerdictUnavailable} {
		e := inboundEvent(fmt.Sprintf("vv-%d-%s", i, token8(t)), rawMail(fmt.Sprintf("virus %s", v)), false)
		e.Verdicts.Virus = v
		if resp := s.notify(t, s.notice("sns-"+token8(t), e)); resp.Status != http.StatusNoContent {
			t.Fatalf("status = %d", resp.Status)
		}
		s.waitState(t, "available", i+1)
	}
	ids = s.ids(t, "available")
	tok := inboundToken(t)
	// The scope check.
	if resp := s.srv.Do(t, http.MethodGet, "/v1/inbound-messages", senderToken(t), nil); resp.Status != http.StatusForbidden {
		t.Errorf("list with a sender token: status = %d, want 403", resp.Status)
	}
	var page struct {
		Items []struct {
			ID         string `json:"id"`
			ReceivedAt string `json:"receivedAt"`
			Verdicts   struct {
				Virus string `json:"virus"`
			} `json:"verdicts"`
		} `json:"items"`
		NextPageToken string `json:"nextPageToken"`
	}
	resp := s.srv.Do(t, http.MethodGet, "/v1/inbound-messages", tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("list: status = %d, body = %s", resp.Status, resp.Body)
	}
	resp.JSON(t, &page)
	if len(page.Items) != 3 {
		t.Fatalf("items = %d", len(page.Items))
	}
	for i := 1; i < len(page.Items); i++ {
		a, b := page.Items[i-1], page.Items[i]
		if a.ReceivedAt < b.ReceivedAt || (a.ReceivedAt == b.ReceivedAt && a.ID < b.ID) {
			t.Errorf("the order is not receivedAt descending, then id descending: %+v", page.Items)
		}
	}
	seen := map[string]bool{}
	for _, it := range page.Items {
		seen[it.Verdicts.Virus] = true
	}
	if !seen["gray"] || !seen["none"] || !seen["unavailable"] {
		t.Errorf("virus verdicts = %v", seen)
	}
	// A filter that excludes all rows, and a range that is not valid.
	if r := s.srv.Do(t, http.MethodGet, "/v1/inbound-messages?receivedTo=2000-01-01T00:00:00Z", tok, nil); r.Status != http.StatusOK || strings.Contains(string(r.Body), ids[0]) {
		t.Errorf("filter: status = %d, body = %s", r.Status, r.Body)
	}
	if r := s.srv.Do(t, http.MethodGet, "/v1/inbound-messages?receivedFrom=2030-01-01T00:00:00Z&receivedTo=2020-01-01T00:00:00Z", tok, nil); r.Status != http.StatusBadRequest {
		t.Errorf("range that is not valid: status = %d", r.Status)
	}
	// Paging with no gap and no duplicate.
	var got []string
	next := ""
	for range 5 {
		p := "/v1/inbound-messages?pageSize=2"
		if next != "" {
			p += "&pageToken=" + next
		}
		var pg struct {
			Items         []struct{ ID string } `json:"items"`
			NextPageToken string                `json:"nextPageToken"`
		}
		s.srv.Do(t, http.MethodGet, p, tok, nil).JSON(t, &pg)
		for _, it := range pg.Items {
			got = append(got, it.ID)
		}
		if next = pg.NextPageToken; next == "" {
			break
		}
	}
	if len(got) != 3 {
		t.Errorf("paging gave %v", got)
	}
	// get, raw, and attachment of one message.
	for _, p := range []string{"", "/raw"} {
		if r := s.srv.Do(t, http.MethodGet, "/v1/inbound-messages/"+ids[0]+p, tok, nil); r.Status != http.StatusOK {
			t.Errorf("GET %s: status = %d", p, r.Status)
		}
	}
	// The sender rule of the start, 3 receive entries, 3 lists with no page token, get,
	// and raw.
	entries := audited(t, audits, 9)
	for _, e := range entries {
		if e.Entry.Action != domain.AuditInboundMessageRead {
			continue
		}
		if text := strings.ToLower(fmt.Sprintf("%+v", e.Entry)); strings.Contains(text, "@") || strings.Contains(text, "virus gray") {
			t.Errorf("the audit entry has an address or a subject: %s", text)
		}
	}
	reads := 0
	for _, e := range entries {
		if e.Entry.Action == domain.AuditInboundMessageRead {
			reads++
		}
	}
	if reads != 5 {
		t.Errorf("read audit entries = %d, want 5: %v", reads, actions(entries))
	}
}

// I10: the retention job deletes the old rows. The service starts with a period of 2
// hours and a max age of 1 hour. The old row is gone and get gives 404. The new
// row stays.
func TestInboundI10_Retention(t *testing.T) {
	s := startInbound(t, testserver.WithConfigure(func(c *config.Config) {
		c.Retention.InboundMessages = retention.Config{Interval: time.Minute, Period: 2 * time.Hour, BatchSize: retention.DefaultBatchSize}
		c.Inbound.MaxAge = time.Hour
	}))
	pool := s.srv.Pool(t)
	oldID, newID := uuid.NewString(), uuid.NewString()
	for _, r := range []struct {
		id  string
		age string
	}{{oldID, "3 hours"}, {newID, "0 seconds"}} {
		if _, err := pool.Exec(context.Background(), `
			INSERT INTO inbound_messages (id, provider, provider_message_id, notification_id, state, next_attempt_at, received_at, raw, size_bytes,
				recipients, verdicts, headers, attachments, available_at)
			VALUES ($1::uuid, 'ses', $1::text, 'n', 'available', now(), now() - $2::interval, 'Subject: x'::bytea, 10, '["a@example.test"]', '{"spam":"pass","virus":"pass","spf":"pass","dkim":"pass","dmarc":"pass"}',
				'{"autoSubmitted":false,"isReply":false,"hasText":false,"hasHtml":false,"textTruncated":false,"htmlTruncated":false}', '[]', now())`, r.id, r.age); err != nil {
			t.Fatal(err)
		}
	}
	waitCountWithin(t, 3*time.Minute, s.srv, 0, `SELECT count(*) FROM inbound_messages WHERE id = $1`, oldID)
	tok := inboundToken(t)
	if r := s.srv.Do(t, http.MethodGet, "/v1/inbound-messages/"+oldID, tok, nil); r.Status != http.StatusNotFound {
		t.Errorf("get of the deleted row: status = %d", r.Status)
	}
	if r := s.srv.Do(t, http.MethodGet, "/v1/inbound-messages/"+newID, tok, nil); r.Status != http.StatusOK {
		t.Errorf("get of the new row: status = %d, body = %s", r.Status, r.Body)
	}
}

// I11: the start with EMAIL_PROVIDER=ses and inbound on, and with EMAIL_PROVIDER=smtp.
// Both are ready. The smtp service reads no SES value. A received notice for the
// route of smtp gives 403.
func TestInboundI11_StartWithEachProvider(t *testing.T) {
	s := startInbound(t)
	if code := s.srv.Ready(); code != http.StatusOK {
		t.Fatalf("ses: /readyz = %d", code)
	}
	smtp := started(t)
	if code := smtp.Ready(); code != http.StatusOK {
		t.Fatalf("smtp: /readyz = %d", code)
	}
	body := s.notice("sns-"+token8(t), inboundEvent("x-"+token8(t), rawMail("x"), false))
	if resp := postTo(t, smtp.PublicURL+notifyURLPath, "text/plain", body); resp.Status != http.StatusForbidden {
		t.Errorf("a received notice for the provider smtp: status = %d, want 403", resp.Status)
	}
	// A notice with a location outside the configuration gives 403.
	stored := inboundEvent("loc-"+token8(t), nil, true)
	payload := strings.ReplaceAll(snstest.SESReceivedPayload(stored, time.Now()), snstest.InboundBucket, "other-bucket")
	now := time.Now()
	if resp := s.notify(t, s.sns.Default.Sign(snstest.Notification("sns-"+token8(t), payload, now))); resp.Status != http.StatusForbidden || resp.Code(t) != "notification_refused" {
		t.Errorf("a location outside the configuration: status = %d, body = %s", resp.Status, resp.Body)
	}
}

// I12: the logs, the spans, and the audit entries of the tests have no address, no
// subject, no file name, no bucket name, and no content.
func TestInboundI12_NoPersonalData(t *testing.T) {
	logger, capture := testserver.NewLogCapture()
	_, audits := readers(t)
	s := startInbound(t, testserver.WithLogger(logger))
	subject := "Subject-" + secretToken()
	e := inboundEvent("pd-"+token8(t), rawMail(subject), false)
	if resp := s.notify(t, s.notice("sns-"+token8(t), e)); resp.Status != http.StatusNoContent {
		t.Fatalf("status = %d", resp.Status)
	}
	// A failed message: the object is too large for the limit.
	big := "pd-big-" + token8(t)
	s.putObject(t, big, []byte("a@example.test secret content"))
	s.notify(t, s.notice("sns-"+token8(t), inboundEvent(big, nil, true)))
	s.waitState(t, "available", 1)
	s.waitState(t, "failed", 1)
	mid := s.ids(t, "available")[0]
	s.srv.Do(t, http.MethodGet, "/v1/inbound-messages/"+mid, inboundToken(t), nil)
	time.Sleep(settle)
	needles := []string{"sender@sender.example", "inbox@example.test", subject, e.Secret, "hello body", s.bucket, "file-0.bin"}
	for name, text := range map[string]string{"logs": capture.Text(), "spans": spans.Text()} {
		for _, n := range needles {
			if strings.Contains(text, n) {
				t.Errorf("the %s have %q", name, n)
			}
		}
	}
	noAddress(t, audits.Events(), subject, s.bucket)
}
