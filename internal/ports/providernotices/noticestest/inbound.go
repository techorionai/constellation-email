package noticestest

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
)

// InboundEvent describes a received message that the harness makes.
type InboundEvent struct {
	// ProviderMessageID is the ID that the provider gives to the message.
	ProviderMessageID string
	// Message is the raw message. The harness puts it in the notification if
	// Stored is false.
	Message []byte
	// Stored is true if the provider stored the message and the notification has
	// a reference only.
	Stored     bool
	Recipients []domain.Address
	Verdicts   domain.Verdicts
	// Unused is true for a notification of an action that the service does not
	// use.
	Unused bool
	// Secret is a text that the harness puts in the diagnostic text of the
	// provider. It must not appear in a result of the decoder.
	Secret string
}

func oneReceipt(t *testing.T, n providernotices.Notification) domain.InboundReceipt {
	t.Helper()
	if len(n.Inbound) != 1 {
		t.Fatalf("the notification has %d receipts, want 1", len(n.Inbound))
	}
	return n.Inbound[0]
}

// runInbound runs the cases N11 to N17.
func runInbound(t *testing.T, h Harness) {
	t.Helper()
	const secret = "SECRET-SUBJECT-xyzzy"
	message := []byte("From: sender@example.test\r\nTo: a@example.test\r\nSubject: " + secret + "\r\n\r\nbody\r\n")
	allPass := domain.Verdicts{
		Spam: domain.VerdictPass, Virus: domain.VerdictPass, SPF: domain.VerdictPass, DKIM: domain.VerdictPass, DMARC: domain.VerdictPass,
	}
	inline := InboundEvent{
		ProviderMessageID: "in-msg-1", Message: message, Recipients: []domain.Address{"a@example.test", "b@example.test"},
		Verdicts: allPass, Secret: secret,
	}
	skip := func(t *testing.T) {
		t.Helper()
		if h.AuthenticInbound == nil {
			t.Skip(h.InboundSkipReason)
		}
	}

	t.Run("N11_inline_message", func(t *testing.T) {
		skip(t)
		n, err := decode(t, h, h.AuthenticInbound(t, inline))
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		r := oneReceipt(t, n)
		if !bytes.Equal(r.Content.Raw, message) || r.Content.Ref != nil {
			t.Errorf("content = %+v, want the message bytes and no reference", r.Content)
		}
		if r.ProviderRef.ID != inline.ProviderMessageID || r.ProviderRef.Provider == "" || r.NotificationID == "" {
			t.Errorf("receipt = %+v", r)
		}
		if !sameRecipients(r.Recipients, inline.Recipients) {
			t.Errorf("recipients = %v, want %v", r.Recipients, inline.Recipients)
		}
		if len(n.Delivery) != 0 {
			t.Errorf("the notification has %d delivery events, want 0", len(n.Delivery))
		}
	})

	t.Run("N12_stored_message", func(t *testing.T) {
		skip(t)
		e := inline
		e.Stored = true
		n, err := decode(t, h, h.AuthenticInbound(t, e))
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		r := oneReceipt(t, n)
		if r.Content.Ref == nil || len(r.Content.Raw) != 0 || r.Content.Ref.Provider == "" || r.Content.Ref.Location == "" {
			t.Errorf("content = %+v, want a reference and no message bytes", r.Content)
		}
	})

	t.Run("N13_changed_byte_is_refused", func(t *testing.T) {
		skip(t)
		_, err := decode(t, h, h.Tamper(t, h.AuthenticInbound(t, inline)))
		if !errors.Is(err, providernotices.ErrRefused) {
			t.Fatalf("error = %v, want ErrRefused", err)
		}
	})

	t.Run("N14_same_notification_two_times", func(t *testing.T) {
		skip(t)
		raw := h.AuthenticInbound(t, inline)
		first, err1 := decode(t, h, raw)
		second, err2 := decode(t, h, raw)
		if err1 != nil || err2 != nil {
			t.Fatalf("errors: %v, %v", err1, err2)
		}
		a, b := oneReceipt(t, first), oneReceipt(t, second)
		if a.NotificationID == "" || a.NotificationID != b.NotificationID || a.ProviderRef != b.ProviderRef {
			t.Errorf("receipts differ: %+v and %+v", a, b)
		}
	})

	t.Run("N15_no_provider_data_in_the_receipt", func(t *testing.T) {
		skip(t)
		for _, stored := range []bool{false, true} {
			e := inline
			e.Stored = stored
			n, err := decode(t, h, h.AuthenticInbound(t, e))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			r := oneReceipt(t, n)
			checkReceiptFields(t, reflect.TypeOf(r))
			meta := r
			meta.Content.Raw = nil
			if text := fmt.Sprintf("%+v", meta); strings.Contains(text, secret) || strings.Contains(text, "SECRET") {
				t.Errorf("the receipt has the subject or the diagnostic text: %s", text)
			}
		}
		_, err := decode(t, h, h.Tamper(t, h.AuthenticInbound(t, inline)))
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("the error has provider text: %v", err)
		}
	})

	t.Run("N16_verdicts", func(t *testing.T) {
		skip(t)
		want := domain.Verdicts{
			Spam: domain.VerdictPass, Virus: domain.VerdictFail, SPF: domain.VerdictGray,
			DKIM: domain.VerdictUnavailable, DMARC: domain.VerdictNone,
		}
		e := inline
		e.Verdicts = want
		n, err := decode(t, h, h.AuthenticInbound(t, e))
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got := oneReceipt(t, n).Verdicts; got != want {
			t.Errorf("verdicts = %+v, want %+v", got, want)
		}
	})

	t.Run("N17_unused_action", func(t *testing.T) {
		skip(t)
		e := inline
		e.Unused = true
		n, err := decode(t, h, h.AuthenticInbound(t, e))
		if err != nil || len(n.Inbound) != 0 || len(n.Delivery) != 0 {
			t.Fatalf("result = %+v, error = %v, want no receipt and no error", n, err)
		}
	})
}

// checkReceiptFields checks that each field of the receipt has a standard type,
// a domain type, or time.Time, and no provider type.
func checkReceiptFields(t *testing.T, typ reflect.Type) {
	t.Helper()
	const domainPkg = "github.com/techorionai/constellation-email/internal/domain"
	for i := range typ.NumField() {
		f := typ.Field(i)
		ft := f.Type
		for ft.Kind() == reflect.Slice || ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if pkg := ft.PkgPath(); pkg != "" && pkg != "time" && pkg != domainPkg {
			t.Errorf("the field %s has the type %s of the package %s", f.Name, ft, pkg)
		}
		if ft.Kind() == reflect.Struct && ft.PkgPath() != "time" && ft.PkgPath() != domainPkg {
			t.Errorf("the field %s has a struct type that is not a domain type", f.Name)
		}
		if ft.Kind() == reflect.Struct && ft.PkgPath() == domainPkg && ft.Name() != "ProviderRef" {
			checkReceiptFields(t, ft)
		}
	}
}
