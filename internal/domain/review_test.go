package domain_test

import (
	"bytes"
	"errors"
	"mime"
	"strconv"
	"strings"
	"testing"

	"github.com/techorionai/constellation-email/internal/domain"
)

func maxLine(raw []byte) int {
	n := 0
	for _, l := range bytes.Split(raw, []byte("\r\n")) {
		n = max(n, len(l))
	}
	return n
}

// R2: BuildMessage folds the header lines. A long References value, a long To
// list, and a long Q-encoded subject give lines of 78 octets or less. A fold
// keeps the value: net/mail reads the same text.
func TestR2_BuildMessageFoldsHeaders(t *testing.T) {
	m := baseMessage()
	var refs []string
	for i := range 100 {
		refs = append(refs, "<ref-"+strconv.Itoa(i)+"-0123456789abcdef@example.test>")
	}
	m.References = refs
	m.InReplyTo = refs[99]
	m.Subject = strings.Repeat("Grüße 日本 ", 40)
	for i := range 49 {
		m.Recipients = append(m.Recipients, domain.Recipient{
			Address: domain.Address("recipient-number-" + strconv.Itoa(i) + "@example.test"), Kind: domain.KindCc, State: domain.RecipientPending,
		})
	}
	raw, err := domain.BuildMessage(m, t0)
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := bytes.Cut(raw, []byte("\r\n\r\n"))
	if n := maxLine(head); n > 78 {
		t.Fatalf("a header line has %d octets, want 78 or less\n%s", n, head)
	}
	h := readMessage(t, raw).Header
	if got := h.Get("References"); got != strings.Join(refs, " ") {
		t.Fatalf("References changed by the fold: %q", got)
	}
	if got, _ := new(mime.WordDecoder).DecodeHeader(h.Get("Subject")); got != m.Subject {
		t.Fatalf("Subject changed by the fold: %q", got)
	}
	if got := len(strings.Split(h.Get("Cc"), ", ")); got != 49 {
		t.Fatalf("Cc has %d addresses, want 49", got)
	}
	// A line that starts with a space is a part of the line before it. No caller
	// text starts a new header.
	for _, l := range strings.Split(string(head), "\r\n") {
		if strings.HasPrefix(l, "X-") {
			t.Fatalf("a caller value made the header %q", l)
		}
	}
}

// R2: a header line of more than 998 octets is an error that names the field,
// and the violation points to the field.
func TestR2_BuildMessageRefusesALongLine(t *testing.T) {
	m := baseMessage()
	m.Subject = strings.Repeat("x", 998)
	_, err := domain.BuildMessage(m, t0)
	var be *domain.BuildError
	if !errors.As(err, &be) || be.Field != "subject" || !errors.Is(err, domain.ErrBuild) {
		t.Fatalf("err = %v, want a BuildError for the subject", err)
	}
	v := domain.BuildViolation(err)
	if v == nil || v.Code != domain.CodeValidationFailed || len(v.Fields) != 1 || v.Fields[0].Field != "/content/subject" {
		t.Fatalf("violation = %+v", v)
	}
	if strings.Contains(err.Error(), "xxx") {
		t.Fatal("the error has a part of the value")
	}
	m.Subject = strings.Repeat("x", 997)
	if _, err := domain.BuildMessage(m, t0); err != nil {
		t.Fatalf("a subject of 997 octets: %v", err)
	}
}

// R2: a message ID in the threading fields is one token of 997 octets or less.
func TestR2_ThreadingIDLimits(t *testing.T) {
	html := (*string)(nil)
	for id, ok := range map[string]bool{
		strings.Repeat("a", 997): true,
		strings.Repeat("a", 998): false,
		"<a b@example.test>":     false,
		"<a@example.test>":       true,
	} {
		in := domain.NewMessageInput{
			From: "a@example.test", To: []string{"b@example.test"}, InReplyTo: id, References: []string{id},
			Content: &domain.ContentInput{Subject: "s", Text: "t", HTML: html},
		}
		if got := in.Validate() == nil; got != ok {
			t.Errorf("message ID of %d octets %q: valid = %v, want %v", len(id), id[:min(len(id), 20)], got, ok)
		}
	}
	// The longest valid ID still builds.
	m := baseMessage()
	m.InReplyTo = strings.Repeat("a", 997)
	m.References = []string{m.InReplyTo}
	if _, err := domain.BuildMessage(m, t0); err != nil {
		t.Fatalf("the longest valid ID: %v", err)
	}
}

// R12: the sender rule check uses the ASCII case rule. The letter U+0130 does
// not give the domain link.test.
func TestR12_SenderAllowedAsciiCase(t *testing.T) {
	rules := []domain.SenderRule{{Kind: domain.KindDomain, Value: "link.test"}}
	if domain.SenderAllowed(rules, "x@lİnk.test") {
		t.Fatal("a domain with U+0130 matched the rule link.test")
	}
	if domain.SenderAllowed(rules, "x@LINK.testK") {
		t.Fatal("a domain with the Kelvin sign matched a rule")
	}
	if !domain.SenderAllowed(rules, "x@LiNk.TEST") {
		t.Fatal("the ASCII case must not matter")
	}
	address := []domain.SenderRule{{Kind: domain.KindAddress, Value: "a@link.test"}}
	if domain.SenderAllowed(address, "a@lİnk.test") || !domain.SenderAllowed(address, "A@LINK.test") {
		t.Fatal("wrong result for an address rule")
	}
}
