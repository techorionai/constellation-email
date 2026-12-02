package domain_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"mime"
	"net/mail"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/techorionai/constellation-email/internal/domain"
)

var t0 = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

func baseMessage() domain.Message {
	return domain.Message{
		ID: "0198a1b2-0000-7000-8000-000000000001", SenderApp: "helpdesk", State: domain.StateQueued,
		From: "noreply@example.test", Subject: "Hello", Text: "Body text.\nSecond line.",
		Recipients: []domain.Recipient{
			{Address: "a@example.test", Kind: domain.KindTo, State: domain.RecipientPending},
		},
		SendAt: t0, NextAttemptAt: t0, CreatedAt: t0, UpdatedAt: t0,
	}
}

func readMessage(t *testing.T, raw []byte) *mail.Message {
	t.Helper()
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("net/mail cannot read the message: %v\n%s", err, raw)
	}
	return m
}

// U1: BuildMessage gives valid RFC 5322 bytes. A bcc recipient is in no header.
func TestU1_BuildMessage(t *testing.T) {
	t.Run("text only", func(t *testing.T) {
		raw, err := domain.BuildMessage(baseMessage(), t0)
		if err != nil {
			t.Fatal(err)
		}
		m := readMessage(t, raw)
		if m.Header.Get("Subject") != "Hello" || m.Header.Get("MIME-Version") != "1.0" || m.Header.Get("Bcc") != "" {
			t.Fatalf("headers = %v", m.Header)
		}
		typ, _, _ := mime.ParseMediaType(m.Header.Get("Content-Type"))
		if typ != "text/plain" {
			t.Fatalf("Content-Type = %q", typ)
		}
		if _, err := m.Header.Date(); err != nil {
			t.Fatalf("Date: %v", err)
		}
	})
	t.Run("text and HTML", func(t *testing.T) {
		m := baseMessage()
		html := "<p>Hi</p>"
		m.HTML = &html
		raw, err := domain.BuildMessage(m, t0)
		if err != nil {
			t.Fatal(err)
		}
		typ, params, _ := mime.ParseMediaType(readMessage(t, raw).Header.Get("Content-Type"))
		if typ != "multipart/alternative" || params["boundary"] == "" {
			t.Fatalf("Content-Type = %q %v", typ, params)
		}
	})
	t.Run("threading and bcc", func(t *testing.T) {
		m := baseMessage()
		m.InReplyTo = "<x@example.test>"
		m.References = []string{"<x@example.test>", "<y@example.test>"}
		m.ReplyTo = "reply@example.test"
		m.FromName = "Jürgen Müller"
		m.Subject = "Grüße 日本"
		m.Recipients = append(m.Recipients,
			domain.Recipient{Address: "cc@example.test", Kind: domain.KindCc, State: domain.RecipientPending},
			domain.Recipient{Address: "secret-bcc@example.test", Kind: domain.KindBcc, State: domain.RecipientPending})
		raw, err := domain.BuildMessage(m, t0)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "secret-bcc@example.test") || strings.Contains(string(raw), "Bcc:") {
			t.Fatalf("the bcc recipient is in a header:\n%s", raw)
		}
		h := readMessage(t, raw).Header
		if h.Get("In-Reply-To") != "<x@example.test>" || h.Get("References") != "<x@example.test> <y@example.test>" ||
			h.Get("Reply-To") != "reply@example.test" || h.Get("Cc") != "cc@example.test" {
			t.Fatalf("headers = %v", h)
		}
		dec := new(mime.WordDecoder)
		if s, _ := dec.DecodeHeader(h.Get("Subject")); s != "Grüße 日本" {
			t.Fatalf("subject = %q", s)
		}
	})
}

// U2: a CR, an LF, a NUL, and U+007F in a header value give an error.
func TestU2_BuildMessageRefusesControlCharacters(t *testing.T) {
	for _, c := range []string{"\r", "\n", "\x00", "\x7f"} {
		for name, mutate := range map[string]func(*domain.Message, string){
			"subject":     func(m *domain.Message, c string) { m.Subject = "a" + c + "Bcc: v@evil.test" },
			"from name":   func(m *domain.Message, c string) { m.FromName = "x" + c + "Bcc: v@evil.test" },
			"from":        func(m *domain.Message, c string) { m.From = domain.Address("a" + c + "@example.test") },
			"recipient":   func(m *domain.Message, c string) { m.Recipients[0].Address = domain.Address("a" + c + "@example.test") },
			"in reply to": func(m *domain.Message, c string) { m.InReplyTo = "<a" + c + "@example.test>" },
			"reference":   func(m *domain.Message, c string) { m.References = []string{"<a" + c + "@example.test>"} },
		} {
			m := baseMessage()
			mutate(&m, c)
			_, err := domain.BuildMessage(m, t0)
			if !errors.Is(err, domain.ErrBuild) {
				t.Errorf("%s with %q: error = %v, want ErrBuild", name, c, err)
			} else if strings.Contains(err.Error(), "evil") || strings.Contains(err.Error(), "@") {
				t.Errorf("%s: the error text has a value of the message: %v", name, err)
			}
		}
	}
}

// U3: the Message-ID is the same for each attempt and has the domain of the sender.
func TestU3_MessageIDIsStable(t *testing.T) {
	m := baseMessage()
	first, err := domain.BuildMessage(m, t0)
	if err != nil {
		t.Fatal(err)
	}
	m.Attempts = 2
	second, err := domain.BuildMessage(m, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want := "<0198a1b2-0000-7000-8000-000000000001@example.test>"
	if a, b := domain.HeaderMessageID(first), domain.HeaderMessageID(second); a != want || b != want {
		t.Fatalf("Message-ID = %q and %q, want %q", a, b, want)
	}
}

// U4: Backoff gives full jitter below min(max, base * 2^(n-1)).
func TestU4_Backoff(t *testing.T) {
	p := domain.RetryPolicy{Base: 30 * time.Second, Max: 30 * time.Minute, Attempts: 8}
	rnd := func() float64 { return 0.999999 }
	for n := 1; n <= 10; n++ {
		ceiling := min(30*time.Minute, 30*time.Second<<(n-1))
		got := p.Backoff(n, rnd)
		if got <= 0 || got > ceiling || got < ceiling-ceiling/100 {
			t.Errorf("attempt %d: %s, want a value just below %s", n, got, ceiling)
		}
		if zero := p.Backoff(n, func() float64 { return 0 }); zero != 0 {
			t.Errorf("attempt %d: with a random value of 0 the delay is %s", n, zero)
		}
	}
	if got := p.Backoff(1000, rnd); got > 30*time.Minute {
		t.Errorf("a large attempt number gives %s", got)
	}
}

func env(attempts int) domain.SendEnv {
	n := 0
	return domain.SendEnv{
		Now: t0, Policy: domain.RetryPolicy{Base: 30 * time.Second, Max: 30 * time.Minute, Attempts: attempts, MaxAge: 12 * time.Hour},
		NewID: func() string { n++; return "s" + strconv.Itoa(n) },
		Rand:  func() float64 { return 0.5 },
	}
}

func twoRecipients(attempt int) domain.Message {
	m := baseMessage()
	m.State, m.Attempts = domain.StateSending, attempt
	m.Recipients = []domain.Recipient{
		{Address: "a@example.test", Kind: domain.KindTo, State: domain.RecipientPending},
		{Address: "b@example.test", Kind: domain.KindTo, State: domain.RecipientPending},
	}
	return m
}

func states(m domain.Message) string {
	var s []string
	for _, r := range m.Recipients {
		s = append(s, string(r.State))
	}
	return strings.Join(s, ",")
}

func eventTypes(o domain.SendOutcome) string {
	var s []string
	for _, e := range o.Events {
		s = append(s, e.Type)
	}
	return strings.Join(s, ",")
}

// U5: the state rules of decision D13.
func TestU5_StateRules(t *testing.T) {
	rej := func(a string, k domain.RejectionKind) domain.RecipientRejection {
		return domain.RecipientRejection{Address: domain.Address(a), Kind: k}
	}
	t.Run("a: no rejection", func(t *testing.T) {
		o := twoRecipients(1).ApplyResult(domain.SendResult{Ref: domain.ProviderRef{Provider: "p", ID: "1"}, MessageIDHeader: "<m>"}, env(8))
		if o.Message.State != domain.StateSent || o.Retry || o.Message.FailureCode != "" || o.Message.SentAt == nil ||
			o.Message.Ref.ID != "1" || o.Message.MessageIDHeader != "<m>" || eventTypes(o) != domain.EventMessageSent {
			t.Fatalf("outcome = %+v", o)
		}
		if o.Events[0].RecipientCount != 2 || o.Events[0].Attempt != 1 {
			t.Fatalf("event = %+v", o.Events[0])
		}
	})
	t.Run("b: one of two rejected permanently", func(t *testing.T) {
		o := twoRecipients(1).ApplyResult(domain.SendResult{Rejected: []domain.RecipientRejection{rej("b@example.test", domain.RejectionPermanent)}}, env(8))
		if o.Message.State != domain.StatePartiallySent || states(o.Message) != "sent,failed" || len(o.Suppressions) != 0 ||
			eventTypes(o) != domain.EventMessageSent+","+domain.EventMessageFailed || o.Message.FailureCode != "" {
			t.Fatalf("outcome = %+v", o)
		}
		if o.Events[1].FailureCode != domain.FailureCodePermanentRejection || o.Events[1].RecipientCount != 1 {
			t.Fatalf("failed event = %+v", o.Events[1])
		}
	})
	t.Run("c: two of two rejected permanently", func(t *testing.T) {
		o := twoRecipients(1).ApplyResult(domain.SendResult{Rejected: []domain.RecipientRejection{
			rej("a@example.test", domain.RejectionPermanent), rej("b@example.test", domain.RejectionMailboxGone)}}, env(8))
		if o.Message.State != domain.StateFailed || o.Message.FailureCode != domain.FailureCodePermanentRejection || o.Retry {
			t.Fatalf("outcome = %+v", o)
		}
	})
	t.Run("d: one transient rejection, then a second attempt", func(t *testing.T) {
		o := twoRecipients(1).ApplyResult(domain.SendResult{Rejected: []domain.RecipientRejection{rej("b@example.test", domain.RejectionTransient)}}, env(8))
		if o.Message.State != domain.StateQueued || !o.Retry || states(o.Message) != "sent,pending" || o.Message.SentAt == nil {
			t.Fatalf("first outcome = %+v", o)
		}
		if !o.Message.NextAttemptAt.After(t0.Add(-time.Second)) || o.Message.NextAttemptAt.After(t0.Add(30*time.Second)) {
			t.Fatalf("next attempt at %s", o.Message.NextAttemptAt)
		}
		next := o.Message.Begin(t0)
		if got := next.Pending(); len(got) != 1 || got[0] != "b@example.test" || next.Attempts != 2 {
			t.Fatalf("pending = %v, attempts = %d", got, next.Attempts)
		}
		o2 := next.ApplyResult(domain.SendResult{}, env(8))
		if o2.Message.State != domain.StateSent || states(o2.Message) != "sent,sent" {
			t.Fatalf("second outcome = %+v", o2)
		}
	})
	t.Run("e: a permanent error", func(t *testing.T) {
		o := twoRecipients(1).ApplyError(&domain.SendError{Kind: domain.FailurePermanent, Reason: "message_rejected"}, env(8))
		if o.Message.State != domain.StateFailed || o.Message.FailureCode != domain.FailureCodePermanentRejection ||
			eventTypes(o) != domain.EventMessageFailed || o.Events[0].RecipientCount != 2 {
			t.Fatalf("outcome = %+v", o)
		}
	})
	t.Run("f: a transient error at the last attempt", func(t *testing.T) {
		o := twoRecipients(8).ApplyError(&domain.SendError{Kind: domain.FailureTransient}, env(8))
		if o.Message.State != domain.StateFailed || o.Message.FailureCode != domain.FailureCodeAttemptsExhausted || o.Retry {
			t.Fatalf("outcome = %+v", o)
		}
	})
	t.Run("g: a provider error at attempt 3", func(t *testing.T) {
		o := twoRecipients(3).ApplyError(&domain.SendError{Kind: domain.FailureProviderUnavailable}, env(8))
		if o.Message.State != domain.StateQueued || !o.Retry || len(o.Events) != 0 || states(o.Message) != "pending,pending" {
			t.Fatalf("outcome = %+v", o)
		}
	})
	t.Run("h: a send time of 13 hours ago", func(t *testing.T) {
		m := twoRecipients(0)
		m.SendAt = t0.Add(-13 * time.Hour)
		if !m.Expired(env(8).Policy, t0) {
			t.Fatal("the message must be expired")
		}
		o := m.Expire(env(8))
		if o.Message.State != domain.StateFailed || o.Message.FailureCode != domain.FailureCodeExpired {
			t.Fatalf("outcome = %+v", o)
		}
		if twoRecipients(0).Expired(env(8).Policy, t0) {
			t.Fatal("a new message is not expired")
		}
	})
	t.Run("i: one recipient sent, one pending at the last attempt", func(t *testing.T) {
		m := twoRecipients(8)
		m.Recipients[0].State = domain.RecipientSent
		o := m.ApplyError(&domain.SendError{Kind: domain.FailureTransient}, env(8))
		if o.Message.State != domain.StatePartiallySent || states(o.Message) != "sent,failed" || o.Message.FailureCode != "" ||
			o.Events[0].FailureCode != domain.FailureCodeAttemptsExhausted {
			t.Fatalf("outcome = %+v", o)
		}
	})
	t.Run("j: a message over the limit", func(t *testing.T) {
		o := twoRecipients(1).TooLarge(env(8))
		if o.Message.State != domain.StateFailed || o.Message.FailureCode != domain.FailureCodePermanentRejection {
			t.Fatalf("outcome = %+v", o)
		}
	})
	t.Run("all recipients suppressed", func(t *testing.T) {
		o := twoRecipients(0).Suppress(map[string]bool{"a@example.test": true, "b@example.test": true}, env(8))
		if o.Message.State != domain.StateSuppressed || eventTypes(o) != domain.EventMessageSuppressed || o.Events[0].RecipientCount != 2 {
			t.Fatalf("outcome = %+v", o)
		}
	})
	t.Run("one recipient suppressed", func(t *testing.T) {
		o := twoRecipients(0).Suppress(map[string]bool{"b@example.test": true}, env(8))
		if o.Message.State != domain.StateSending || states(o.Message) != "pending,suppressed" || len(o.Events) != 0 {
			t.Fatalf("outcome = %+v", o)
		}
	})
}

// U6: only the rejection mailbox_gone makes a suppression.
func TestU6_SuppressionRule(t *testing.T) {
	for kind, want := range map[domain.RejectionKind]int{
		domain.RejectionMailboxGone: 1, domain.RejectionPermanent: 0, domain.RejectionTransient: 0,
	} {
		o := twoRecipients(1).ApplyResult(domain.SendResult{Rejected: []domain.RecipientRejection{{Address: "B@Example.test", Kind: kind}}}, env(8))
		if len(o.Suppressions) != want || len(o.Notes) != want {
			t.Fatalf("%s: suppressions = %d, notes = %d, want %d", kind, len(o.Suppressions), len(o.Notes), want)
		}
		if want == 1 {
			s := o.Suppressions[0]
			if s.Reason != domain.ReasonBounce || s.MessageID != string(baseMessage().ID) || s.Address != "b@example.test" {
				t.Fatalf("suppression = %+v", s)
			}
			if raw, _ := json.Marshal(o.Notes[0]); strings.Contains(string(raw), "@") {
				t.Fatalf("the audit note has an address: %s", raw)
			}
		}
	}
}

// U16: the data of each event matches the data schema of its event type.
func TestU16_EventDataMatchesSchema(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi/email-event-types.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		EventTypes []struct {
			Type       string          `json:"type"`
			DataSchema json.RawMessage `json:"dataSchema"`
		} `json:"eventTypes"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	schemas := map[string]*jsonschema.Schema{}
	for _, et := range file.EventTypes {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(et.DataSchema))
		if err != nil {
			t.Fatal(err)
		}
		c := jsonschema.NewCompiler()
		if err := c.AddResource("mem:///"+et.Type+".json", doc); err != nil {
			t.Fatal(err)
		}
		s, err := c.Compile("mem:///" + et.Type + ".json")
		if err != nil {
			t.Fatal(err)
		}
		schemas[et.Type] = s
	}
	id := domain.MessageID("0198a1b2-0000-7000-8000-000000000001")
	for _, e := range []domain.MessageEvent{
		{Type: domain.EventMessageSent, MessageID: id, SenderApp: "helpdesk", RecipientCount: 2, Attempt: 1},
		{Type: domain.EventMessageFailed, MessageID: id, SenderApp: "helpdesk", RecipientCount: 1, Attempt: 8, FailureCode: domain.FailureCodeExpired},
		{Type: domain.EventMessageSuppressed, MessageID: id, SenderApp: "helpdesk", RecipientCount: 1},
	} {
		data, err := json.Marshal(e.Data())
		if err != nil {
			t.Fatal(err)
		}
		inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		s, ok := schemas[e.Type]
		if !ok {
			t.Fatalf("no schema for %s", e.Type)
		}
		if err := s.Validate(inst); err != nil {
			t.Errorf("%s: %v", e.Type, err)
		}
		if e.Subject() != "messages/"+string(id) {
			t.Errorf("subject = %q", e.Subject())
		}
	}
}

// U6: the subject of each event matches the subject pattern of each event model in
// the OpenAPI file. The test reads the pattern of each event model from the file.
func TestU6_EventSubjectsMatchOpenAPIPatterns(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi/Constellation.Email.openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Pattern string `yaml:"pattern"`
				} `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	const uuid = "0198a1b2-0000-7000-8000-000000000001"
	checked := 0
	for name, sch := range spec.Components.Schemas {
		pattern := sch.Properties["subject"].Pattern
		var subject string
		switch {
		case strings.HasPrefix(pattern, "^messages/"):
			subject = domain.MessageEvent{MessageID: uuid}.Subject()
		case strings.HasPrefix(pattern, "^inbound-messages/"):
			subject = domain.InboundSubject(uuid)
		default:
			continue
		}
		checked++
		if !regexp.MustCompile(pattern).MatchString(subject) {
			t.Errorf("%s: the subject %q does not match %s", name, subject, pattern)
		}
	}
	if checked != 7 {
		t.Fatalf("checked %d event models, want 7", checked)
	}
}

func TestInputValidation(t *testing.T) {
	ok := domain.NewMessageInput{From: "a@example.test", To: []string{"b@example.test"}, Content: &domain.ContentInput{Subject: "s", Text: "t"}}
	if v := ok.Validate(); v != nil {
		t.Fatalf("a valid input gave %+v", v)
	}
	many := make([]string, 51)
	for i := range many {
		many[i] = "r@example.test"
	}
	refs := make([]string, 101)
	for i := range refs {
		refs[i] = "<a@example.test>"
	}
	vars := map[string]string{}
	for i := range 51 {
		vars["v"+strings.Repeat("a", i)] = "x"
	}
	for name, mutate := range map[string]func(*domain.NewMessageInput){
		"51 recipients":     func(in *domain.NewMessageInput) { in.To = many },
		"LF in from name":   func(in *domain.NewMessageInput) { in.FromName = "x\nBcc: a@example.test" },
		"CR in subject":     func(in *domain.NewMessageInput) { in.Content.Subject = "x\r" },
		"LF in address":     func(in *domain.NewMessageInput) { in.To = []string{"a@example.test\nBcc: v@evil.test"} },
		"space in address":  func(in *domain.NewMessageInput) { in.Cc = []string{"a b@example.test"} },
		"CR in in reply to": func(in *domain.NewMessageInput) { in.InReplyTo = "<a\r@example.test>" },
		"101 references":    func(in *domain.NewMessageInput) { in.References = refs },
		"999 character ref": func(in *domain.NewMessageInput) { in.References = []string{strings.Repeat("a", 999)} },
		"51 variables": func(in *domain.NewMessageInput) {
			in.Content = nil
			in.Template = &domain.TemplateRef{Key: "k", Variables: vars}
		},
		"variable name": func(in *domain.NewMessageInput) {
			in.Content = nil
			in.Template = &domain.TemplateRef{Key: "k", Variables: map[string]string{"a b": "x"}}
		},
		"10001 character val": func(in *domain.NewMessageInput) {
			in.Content = nil
			in.Template = &domain.TemplateRef{Key: "k", Variables: map[string]string{"a": strings.Repeat("x", 10001)}}
		},
	} {
		in := ok
		c := *ok.Content
		in.Content = &c
		mutate(&in)
		v := in.Validate()
		if v == nil || v.Code != domain.CodeValidationFailed {
			t.Errorf("%s: violation = %+v", name, v)
			continue
		}
		if strings.Contains(v.Error(), "evil") {
			t.Errorf("%s: the error has a value of the request", name)
		}
	}
	if v := domain.CheckSendAt(t0.Add(8*24*time.Hour), t0); v == nil {
		t.Error("a send time 8 days away must fail")
	}
	if v := domain.CheckSendAt(t0.Add(-time.Hour), t0); v != nil {
		t.Error("a send time in the past is valid")
	}
}
