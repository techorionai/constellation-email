// Package sendertest is the contract test suite of the provider port
// mailsender.Sender. Each adapter calls Run in its tests with a Harness for its
// provider or for an emulator of it. A case that needs an optional function of
// the Harness is skipped when the Harness does not give the function.
package sendertest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"net/mail"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/mailsender"
)

// Received is a message that the provider received. The fields do not depend on
// the provider.
type Received struct {
	// EnvelopeFrom is the sender of the envelope.
	EnvelopeFrom string
	// EnvelopeTo are the recipients of the envelope.
	EnvelopeTo []string
	// Raw is the RFC 5322 message that the provider received.
	Raw []byte
}

// Harness connects the suite to a provider or to an emulator of it.
type Harness struct {
	// New returns a sender for the provider. It is called for each case.
	New func(t *testing.T) mailsender.Sender
	// NewLarge returns a sender with a long time limit for a send (optional).
	// The suite uses it for the case that sends a message of the maximum size,
	// because this send needs more time on a busy machine. The other cases use
	// New. If NewLarge is not set, the suite uses New for this case.
	NewLarge func(t *testing.T) mailsender.Sender
	// Received returns the messages that the provider received. The suite finds
	// a message by its subject.
	Received func(ctx context.Context) ([]Received, error)
	// Stop stops the provider (optional). The harness starts it again at the
	// cleanup of t.
	Stop func(t *testing.T)
	// Stall makes the provider accept a connection and give no answer
	// (optional). The harness restores the provider at the cleanup of t.
	Stall func(t *testing.T)
	// RejectAddress is an address that the provider rejects permanently
	// (optional).
	RejectAddress domain.Address
	// DeferAddress is an address that the provider rejects temporarily
	// (optional).
	DeferAddress domain.Address
	// Timeout is the time limit of a send that the sender from New has. It
	// defaults to 30 seconds.
	Timeout time.Duration
	// SkipReason gives the reason that a provider cannot run a case (optional).
	// The key is the case ID, for example C9. The suite skips the case with this
	// reason.
	SkipReason map[string]string
}

var seq atomic.Int64

// token returns a text that is unique in the run. A case puts it in the subject.
func token(name string) string {
	return fmt.Sprintf("%s-%d-%d", name, time.Now().UnixNano(), seq.Add(1))
}

// testMessage builds a message with a unique subject.
func testMessage(subject string, to ...domain.Address) domain.Message {
	if len(to) == 0 {
		to = []domain.Address{"to1@example.test"}
	}
	m := domain.Message{
		ID:        domain.MessageID(fmt.Sprintf("00000000-0000-4000-8000-%012d", seq.Add(1))),
		SenderApp: "contract",
		From:      "sender@example.test",
		Subject:   subject,
		Text:      "Hello.\nThis is a test.",
	}
	for _, a := range to {
		m.Recipients = append(m.Recipients, domain.Recipient{Address: a, Kind: domain.KindTo, State: domain.RecipientPending})
	}
	return m
}

func outbound(t *testing.T, m domain.Message) mailsender.OutboundMessage {
	t.Helper()
	raw, err := domain.BuildMessage(m, time.Now())
	if err != nil {
		t.Fatalf("build the message: %v", err)
	}
	out := mailsender.OutboundMessage{MessageID: m.ID, From: m.From, Raw: raw}
	for _, r := range m.Recipients {
		out.Recipients = append(out.Recipients, r.Address)
	}
	return out
}

type parsed struct {
	Received
	msg *mail.Message
}

func (p parsed) header(name string) string {
	dec := new(mime.WordDecoder)
	v := p.msg.Header.Get(name)
	if d, err := dec.DecodeHeader(v); err == nil {
		return d
	}
	return v
}

// find waits for a received message with the subject and returns it. It fails
// the test if the message does not come.
func (h Harness) find(t *testing.T, subject string) parsed {
	t.Helper()
	p, ok := h.wait(t, subject, 10*time.Second)
	if !ok {
		t.Fatalf("the provider did not receive the message with the subject %q", subject)
	}
	return p
}

// wait looks for a received message with the subject until the limit.
func (h Harness) wait(t *testing.T, subject string, limit time.Duration) (parsed, bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		all, err := h.Received(ctx)
		cancel()
		if err != nil {
			t.Fatalf("read the received messages: %v", err)
		}
		for _, r := range all {
			msg, err := mail.ReadMessage(bytes.NewReader(r.Raw))
			if err != nil {
				continue
			}
			p := parsed{Received: r, msg: msg}
			if p.header("Subject") == subject {
				return p, true
			}
		}
		if time.Now().After(deadline) {
			return parsed{}, false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (h Harness) timeout() time.Duration {
	if h.Timeout > 0 {
		return h.Timeout
	}
	return 30 * time.Second
}

func asSendError(t *testing.T, err error) *domain.SendError {
	t.Helper()
	var se *domain.SendError
	if !errors.As(err, &se) {
		t.Fatalf("the error is %T (%v), want a *domain.SendError", err, err)
	}
	return se
}

func lower(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(s)
	}
	return out
}

// Run runs the cases C1 to C13 of the suite.
func Run(t *testing.T, h Harness) {
	t.Helper()
	ctx := context.Background()

	t.Run("C1_text_message", func(t *testing.T) {
		s := h.New(t)
		subject := token("C1")
		res, err := s.Send(ctx, outbound(t, testMessage(subject)))
		if err != nil {
			t.Fatalf("send: %v", err)
		}
		p := h.find(t, subject)
		if got := p.header("From"); !strings.Contains(got, "sender@example.test") {
			t.Errorf("From = %q", got)
		}
		if got := p.header("To"); !strings.Contains(got, "to1@example.test") {
			t.Errorf("To = %q", got)
		}
		if got := strings.TrimSpace(p.msg.Header.Get("Message-Id")); got == "" || got != res.MessageIDHeader {
			t.Errorf("the received Message-ID %q is not equal to the result %q", got, res.MessageIDHeader)
		}
	})

	t.Run("C2_text_and_html", func(t *testing.T) {
		s := h.New(t)
		subject := token("C2")
		m := testMessage(subject)
		html := "<p>Hello.</p>"
		m.HTML = &html
		if _, err := s.Send(ctx, outbound(t, m)); err != nil {
			t.Fatalf("send: %v", err)
		}
		p := h.find(t, subject)
		typ, _, err := mime.ParseMediaType(p.msg.Header.Get("Content-Type"))
		if err != nil || typ != "multipart/alternative" {
			t.Fatalf("Content-Type = %q (%v), want multipart/alternative", p.msg.Header.Get("Content-Type"), err)
		}
		raw := string(p.Raw)
		if strings.Count(raw, "Content-Type: text/plain") != 1 || strings.Count(raw, "Content-Type: text/html") != 1 {
			t.Errorf("the message does not have one text part and one HTML part")
		}
	})

	t.Run("C3_non_ascii", func(t *testing.T) {
		s := h.New(t)
		subject := token("C3") + " Grüße ñ 日本"
		m := testMessage(subject)
		m.FromName = "Jürgen Müller"
		if _, err := s.Send(ctx, outbound(t, m)); err != nil {
			t.Fatalf("send: %v", err)
		}
		p := h.find(t, subject)
		if got := p.header("From"); !strings.Contains(got, "Jürgen Müller") {
			t.Errorf("From = %q", got)
		}
	})

	t.Run("C4_recipient_kinds", func(t *testing.T) {
		s := h.New(t)
		subject := token("C4")
		m := testMessage(subject, "to1@example.test", "to2@example.test")
		m.Recipients = append(m.Recipients,
			domain.Recipient{Address: "cc1@example.test", Kind: domain.KindCc, State: domain.RecipientPending},
			domain.Recipient{Address: "bcc1@example.test", Kind: domain.KindBcc, State: domain.RecipientPending})
		if _, err := s.Send(ctx, outbound(t, m)); err != nil {
			t.Fatalf("send: %v", err)
		}
		p := h.find(t, subject)
		got := strings.Join(lower(p.EnvelopeTo), ",")
		for _, want := range []string{"to1@example.test", "to2@example.test", "cc1@example.test", "bcc1@example.test"} {
			if !strings.Contains(got, want) {
				t.Errorf("the envelope has no %s: %s", want, got)
			}
		}
		if strings.Contains(strings.ToLower(string(p.Raw)), "bcc1@example.test") {
			t.Errorf("a header has the bcc address")
		}
	})

	t.Run("C5_threading", func(t *testing.T) {
		s := h.New(t)
		subject := token("C5")
		m := testMessage(subject)
		m.InReplyTo = "<a@example.test>"
		m.References = []string{"<a@example.test>", "<b@example.test>"}
		if _, err := s.Send(ctx, outbound(t, m)); err != nil {
			t.Fatalf("send: %v", err)
		}
		p := h.find(t, subject)
		if got := p.msg.Header.Get("In-Reply-To"); got != "<a@example.test>" {
			t.Errorf("In-Reply-To = %q", got)
		}
		if got := p.msg.Header.Get("References"); got != "<a@example.test> <b@example.test>" {
			t.Errorf("References = %q", got)
		}
	})

	t.Run("C6_provider_reference", func(t *testing.T) {
		s := h.New(t)
		res, err := s.Send(ctx, outbound(t, testMessage(token("C6"))))
		if err != nil {
			t.Fatalf("send: %v", err)
		}
		if res.Ref.Provider == "" || res.Ref.ID == "" {
			t.Errorf("the reference %+v has an empty field", res.Ref)
		}
	})

	t.Run("C7_provider_stopped", func(t *testing.T) {
		if h.Stop == nil {
			t.Skip("the harness has no Stop function")
		}
		s := h.New(t)
		h.Stop(t)
		start := time.Now()
		_, err := s.Send(ctx, outbound(t, testMessage(token("C7"))))
		if se := asSendError(t, err); se.Kind != domain.FailureTransient {
			t.Errorf("kind = %s, want transient", se.Kind)
		}
		if d := time.Since(start); d > h.timeout()+5*time.Second {
			t.Errorf("the send took %s", d)
		}
	})

	t.Run("C8_cancelled_context", func(t *testing.T) {
		s := h.New(t)
		subject := token("C8")
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := s.Send(cctx, outbound(t, testMessage(subject)))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want a context error", err)
		}
		if _, ok := h.wait(t, subject, 500*time.Millisecond); ok {
			t.Errorf("the provider received a message of a cancelled send")
		}
	})

	t.Run("C9_permanent_rejection", func(t *testing.T) {
		if r := h.SkipReason["C9"]; r != "" {
			t.Skip(r)
		}
		if h.RejectAddress == "" {
			t.Skip("the harness has no RejectAddress")
		}
		s := h.New(t)
		subject := token("C9")
		res, err := s.Send(ctx, outbound(t, testMessage(subject, h.RejectAddress, "ok1@example.test")))
		if err != nil {
			t.Fatalf("send: %v", err)
		}
		if len(res.Rejected) != 1 || !strings.EqualFold(string(res.Rejected[0].Address), string(h.RejectAddress)) ||
			(res.Rejected[0].Kind != domain.RejectionMailboxGone && res.Rejected[0].Kind != domain.RejectionPermanent) {
			t.Fatalf("rejected = %+v", res.Rejected)
		}
		p := h.find(t, subject)
		if !strings.Contains(strings.Join(lower(p.EnvelopeTo), ","), "ok1@example.test") {
			t.Errorf("the other recipient did not receive the message")
		}
	})

	t.Run("C10_limits", func(t *testing.T) {
		newSender := h.New
		if h.NewLarge != nil {
			newSender = h.NewLarge
		}
		s := newSender(t)
		caps := s.Capabilities()
		subject := token("C10a")
		var to []domain.Address
		for i := range caps.MaxRecipients {
			to = append(to, domain.Address(fmt.Sprintf("r%d@example.test", i)))
		}
		if _, err := s.Send(ctx, outbound(t, testMessage(subject, to...))); err != nil {
			t.Fatalf("send to %d recipients: %v", caps.MaxRecipients, err)
		}
		p := h.find(t, subject)
		if len(p.EnvelopeTo) != caps.MaxRecipients {
			t.Errorf("the envelope has %d recipients, want %d", len(p.EnvelopeTo), caps.MaxRecipients)
		}
		subject = token("C10b")
		m := testMessage(subject)
		m.Text = sizedText(t, m, caps.MaxMessageBytes-1024)
		raw := outbound(t, m)
		if len(raw.Raw) > caps.MaxMessageBytes-512 || len(raw.Raw) < caps.MaxMessageBytes-2048 {
			t.Fatalf("the test message has %d bytes, want about %d", len(raw.Raw), caps.MaxMessageBytes-1024)
		}
		if _, err := s.Send(ctx, raw); err != nil {
			t.Fatalf("send of %d bytes: %v", len(raw.Raw), err)
		}
		h.find(t, subject)
	})

	t.Run("C11_provider_does_not_answer", func(t *testing.T) {
		if h.Stall == nil {
			t.Skip("the harness has no Stall function")
		}
		s := h.New(t)
		h.Stall(t)
		start := time.Now()
		_, err := s.Send(ctx, outbound(t, testMessage(token("C11"))))
		if se := asSendError(t, err); se.Kind != domain.FailureTransient {
			t.Errorf("kind = %s, want transient", se.Kind)
		}
		if d := time.Since(start); d > h.timeout()+5*time.Second {
			t.Errorf("the send took %s", d)
		}
	})

	t.Run("C12_capabilities", func(t *testing.T) {
		caps := h.New(t).Capabilities()
		if caps.MaxRecipients < domain.MaxRecipients {
			t.Errorf("MaxRecipients = %d, want %d or more", caps.MaxRecipients, domain.MaxRecipients)
		}
		if caps.MaxMessageBytes < 4<<20 {
			t.Errorf("MaxMessageBytes = %d, want 4 MiB or more", caps.MaxMessageBytes)
		}
	})

	t.Run("C13_transient_rejection", func(t *testing.T) {
		if r := h.SkipReason["C13"]; r != "" {
			t.Skip(r)
		}
		if h.DeferAddress == "" {
			t.Skip("the harness has no DeferAddress")
		}
		s := h.New(t)
		subject := token("C13")
		res, err := s.Send(ctx, outbound(t, testMessage(subject, h.DeferAddress, "ok2@example.test")))
		if err != nil {
			t.Fatalf("send: %v", err)
		}
		if len(res.Rejected) != 1 || !strings.EqualFold(string(res.Rejected[0].Address), string(h.DeferAddress)) ||
			res.Rejected[0].Kind != domain.RejectionTransient {
			t.Fatalf("rejected = %+v", res.Rejected)
		}
		p := h.find(t, subject)
		if !strings.Contains(strings.Join(lower(p.EnvelopeTo), ","), "ok2@example.test") {
			t.Errorf("the other recipient did not receive the message")
		}
	})
}

// sizedText returns a text so that the RFC 5322 bytes of m with this text have
// about the wanted size.
func sizedText(t *testing.T, m domain.Message, want int) string {
	t.Helper()
	line := strings.Repeat("a", 70) + "\n"
	n := want / len(line)
	for range 4 {
		m.Text = strings.Repeat(line, n)
		raw, err := domain.BuildMessage(m, time.Now())
		if err != nil {
			t.Fatalf("build the sized message: %v", err)
		}
		diff := want - len(raw)
		if diff > -256 && diff < 256 {
			return m.Text
		}
		n += diff / len(line)
	}
	return strings.Repeat(line, n)
}
