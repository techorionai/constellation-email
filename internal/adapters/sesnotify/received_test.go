package sesnotify_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/adapters/sesnotify"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
)

func receivedJSON(action, extra string, recipients []string, verdicts string) string {
	rs := make([]string, len(recipients))
	for i, r := range recipients {
		rs[i] = `"` + r + `"`
	}
	return fmt.Sprintf(`{"notificationType":"Received","mail":{"messageId":"m-1","commonHeaders":{"subject":"SECRET"}},`+
		`"receipt":{"timestamp":"2026-01-02T03:04:05.000Z","recipients":[%s],%s"action":{%s}}%s}`,
		strings.Join(rs, ","), verdicts, action, extra)
}

func decode(t *testing.T, d sesnotify.Decoder, payload string) (providernotices.Notification, error) {
	t.Helper()
	return d.DecodePayload(context.Background(), []byte(payload), "n-1", time.Now())
}

// U8: the action types, the encodings, the client-side encryption, the other
// actions, the recipients, and the verdict map.
func TestU8_Received(t *testing.T) {
	d := sesnotify.New(sesnotify.WithInbound("bkt", "mail/"))
	msg := "Subject: hi\r\n\r\nbody"
	t.Run("sns_base64", func(t *testing.T) {
		n, err := decode(t, d, receivedJSON(`"type":"SNS","encoding":"BASE64"`, `,"content":"`+base64.StdEncoding.EncodeToString([]byte(msg))+`"`, []string{"a@example.test"}, ""))
		if err != nil || len(n.Inbound) != 1 || string(n.Inbound[0].Content.Raw) != msg || n.Inbound[0].Content.Ref != nil {
			t.Fatalf("result = %+v, %v", n, err)
		}
		if n.Inbound[0].ProviderRef != (domain.ProviderRef{Provider: "ses", ID: "m-1"}) || n.Inbound[0].NotificationID != "n-1" {
			t.Errorf("receipt = %+v", n.Inbound[0])
		}
	})
	t.Run("sns_utf8", func(t *testing.T) {
		n, err := decode(t, d, receivedJSON(`"type":"SNS","encoding":"UTF8"`, `,"content":"hello"`, []string{"a@example.test"}, ""))
		if err != nil || string(n.Inbound[0].Content.Raw) != "hello" {
			t.Fatalf("result = %+v, %v", n, err)
		}
	})
	t.Run("s3", func(t *testing.T) {
		n, err := decode(t, d, receivedJSON(`"type":"S3","bucketName":"bkt","objectKey":"mail/m-1"`, "", []string{"a@example.test"}, ""))
		if err != nil || n.Inbound[0].Content.Ref == nil || n.Inbound[0].Content.Ref.Provider != "ses" || len(n.Inbound[0].Content.Raw) != 0 {
			t.Fatalf("result = %+v, %v", n, err)
		}
	})
	t.Run("kms_key", func(t *testing.T) {
		_, err := decode(t, d, receivedJSON(`"type":"S3","bucketName":"bkt","objectKey":"mail/m-1","kmsKeyArn":"arn:aws:kms:us-east-1:1:key/k"`, "", []string{"a@example.test"}, ""))
		if !errors.Is(err, providernotices.ErrMalformed) || providernotices.Reason(err) != "ses_client_side_encryption" {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("lambda_action", func(t *testing.T) {
		n, err := decode(t, d, receivedJSON(`"type":"Lambda","functionArn":"x"`, "", []string{"a@example.test"}, ""))
		if err != nil || len(n.Inbound) != 0 {
			t.Fatalf("result = %+v, %v", n, err)
		}
	})
	t.Run("recipients", func(t *testing.T) {
		var many []string
		for i := range 101 {
			many = append(many, fmt.Sprintf("u%d@example.test", i))
		}
		n, err := decode(t, d, receivedJSON(`"type":"SNS","encoding":"UTF8"`, `,"content":"x"`, many, ""))
		if err != nil || len(n.Inbound[0].Recipients) != 100 {
			t.Fatalf("recipients = %d, %v", len(n.Inbound[0].Recipients), err)
		}
		_, err = decode(t, d, receivedJSON(`"type":"SNS","encoding":"UTF8"`, `,"content":"x"`, nil, ""))
		if !errors.Is(err, providernotices.ErrMalformed) {
			t.Fatalf("error = %v, want ErrMalformed", err)
		}
	})
	t.Run("verdicts", func(t *testing.T) {
		v := `"spamVerdict":{"status":"PASS"},"virusVerdict":{"status":"FAIL"},"spfVerdict":{"status":"GRAY"},"dkimVerdict":{"status":"PROCESSING_FAILED"},"dmarcVerdict":{"status":"DISABLED"},`
		n, err := decode(t, d, receivedJSON(`"type":"SNS","encoding":"UTF8"`, `,"content":"x"`, []string{"a@example.test"}, v))
		want := domain.Verdicts{Spam: domain.VerdictPass, Virus: domain.VerdictFail, SPF: domain.VerdictGray, DKIM: domain.VerdictUnavailable, DMARC: domain.VerdictNone}
		if err != nil || n.Inbound[0].Verdicts != want {
			t.Fatalf("verdicts = %+v, %v", n.Inbound[0].Verdicts, err)
		}
		n, _ = decode(t, d, receivedJSON(`"type":"SNS","encoding":"UTF8"`, `,"content":"x"`, []string{"a@example.test"}, ""))
		if n.Inbound[0].Verdicts.Virus != domain.VerdictNone {
			t.Errorf("a missing verdict is %q, want none", n.Inbound[0].Verdicts.Virus)
		}
	})
	t.Run("no_subject_in_receipt", func(t *testing.T) {
		n, _ := decode(t, d, receivedJSON(`"type":"S3","bucketName":"bkt","objectKey":"mail/m-1"`, "", []string{"a@example.test"}, ""))
		if text := fmt.Sprintf("%+v", n); strings.Contains(text, "SECRET") {
			t.Errorf("the receipt has the subject: %s", text)
		}
	})
}

// U8a: the source rule for an S3 action.
func TestU8a_SourceRule(t *testing.T) {
	d := sesnotify.New(sesnotify.WithInbound("bkt", "mail/"))
	for name, action := range map[string]string{
		"other_bucket":   `"type":"S3","bucketName":"other","objectKey":"mail/m-1"`,
		"key_outside":    `"type":"S3","bucketName":"bkt","objectKey":"private/m-1"`,
		"no_key":         `"type":"S3","bucketName":"bkt"`,
		"traversal_form": `"type":"S3","bucketName":"bkt","objectKey":"other/mail/m-1"`,
	} {
		_, err := decode(t, d, receivedJSON(action, "", []string{"a@example.test"}, ""))
		if !errors.Is(err, providernotices.ErrRefused) {
			t.Errorf("%s: error = %v, want ErrRefused", name, err)
		}
		if err != nil && (strings.Contains(err.Error(), "bkt") || strings.Contains(err.Error(), "private")) {
			t.Errorf("%s: the error text has the location: %v", name, err)
		}
	}
	none := sesnotify.New()
	_, err := decode(t, none, receivedJSON(`"type":"S3","bucketName":"bkt","objectKey":"mail/m-1"`, "", []string{"a@example.test"}, ""))
	if !errors.Is(err, providernotices.ErrRefused) {
		t.Errorf("no bucket configured: error = %v, want ErrRefused", err)
	}
	n, err := decode(t, d, receivedJSON(`"type":"S3","bucketName":"bkt","objectKey":"mail/m-1"`, "", []string{"a@example.test"}, ""))
	if err != nil || len(n.Inbound) != 1 {
		t.Errorf("configured location: %+v, %v", n, err)
	}
}

// R2: with inbound off, an S3 action gives no receipt and no error, also with no
// bucket and with another location. The route then answers 204 (decision D8).
func TestInboundOffKeepsV020(t *testing.T) {
	for name, d := range map[string]sesnotify.Decoder{
		"no_bucket":      sesnotify.New(sesnotify.WithInboundEnabled(false)),
		"other_location": sesnotify.New(sesnotify.WithInbound("bkt", "mail/"), sesnotify.WithInboundEnabled(false)),
	} {
		n, err := decode(t, d, receivedJSON(`"type":"S3","bucketName":"other","objectKey":"private/m-1"`, "", []string{"a@example.test"}, ""))
		if err != nil || len(n.Inbound) != 0 {
			t.Errorf("%s: result = %+v, %v, want no receipt and no error", name, n, err)
		}
	}
	on := sesnotify.New(sesnotify.WithInboundEnabled(true))
	if _, err := decode(t, on, receivedJSON(`"type":"S3","bucketName":"bkt","objectKey":"mail/m-1"`, "", []string{"a@example.test"}, "")); !errors.Is(err, providernotices.ErrRefused) {
		t.Errorf("inbound on with no bucket: error = %v, want ErrRefused", err)
	}
}
