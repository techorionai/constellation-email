package domain_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
	"gopkg.in/yaml.v3"

	"github.com/techorionai/constellation-email/api/openapi"
	"github.com/techorionai/constellation-email/internal/domain"
)

func parse(t *testing.T, raw string) domain.InboundMessage {
	t.Helper()
	m, err := domain.ParseInbound([]byte(raw), domain.DefaultInboundLimits(), testCharsets)
	if err != nil {
		t.Fatalf("ParseInbound: %v", err)
	}
	return m
}

// testCharsets decodes windows-1252 and iso-8859-1 for the tests. The domain does
// not import the charset tables, so the test file brings its own function.
func testCharsets(cs string, r io.Reader) (io.Reader, error) {
	switch strings.ToLower(cs) {
	case "windows-1252":
		return charmap.Windows1252.NewDecoder().Reader(r), nil
	}
	return nil, errors.New("unknown charset")
}

func crlf(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

const simpleHeaders = "From: Alice <alice@example.test>\nTo: bob@example.test\nSubject: Hello\nDate: Mon, 02 Jan 2006 15:04:05 +0000\nMessage-ID: <abc@example.test>\n"

// U1: parser output for the common message forms.
func TestU1_ParserForms(t *testing.T) {
	t.Run("plain", func(t *testing.T) {
		m := parse(t, crlf(simpleHeaders+"\nbody text\n"))
		if m.Text != "body text\r\n" || !m.HasText || m.HasHTML || len(m.Attachments) != 0 {
			t.Fatalf("message = %+v", m)
		}
		if len(m.From) != 1 || m.From[0].Address != "alice@example.test" || m.From[0].Name != "Alice" {
			t.Errorf("from = %+v", m.From)
		}
		if m.Subject != "Hello" || m.MessageID != "<abc@example.test>" || m.Date == nil {
			t.Errorf("subject = %q, id = %q, date = %v", m.Subject, m.MessageID, m.Date)
		}
	})
	t.Run("alternative", func(t *testing.T) {
		m := parse(t, crlf(simpleHeaders+`Content-Type: multipart/alternative; boundary="b1"

--b1
Content-Type: text/plain; charset=utf-8

plain
--b1
Content-Type: text/html; charset=utf-8

<p>html</p>
--b1--
`))
		if !strings.HasPrefix(m.Text, "plain") || !strings.HasPrefix(m.HTML, "<p>html</p>") || len(m.Attachments) != 0 {
			t.Fatalf("message = %+v", m)
		}
	})
	t.Run("mixed_with_attachments_and_inline_image", func(t *testing.T) {
		pdf := base64.StdEncoding.EncodeToString([]byte("PDFDATA"))
		m := parse(t, crlf(simpleHeaders+`Content-Type: multipart/mixed; boundary="m"

--m
Content-Type: text/plain

see attached
--m
Content-Type: application/pdf; name="report.pdf"
Content-Disposition: attachment; filename="report.pdf"
Content-Transfer-Encoding: base64

`+pdf+`
--m
Content-Type: image/png
Content-Disposition: inline; filename="logo.png"
Content-ID: <logo@example.test>
Content-Transfer-Encoding: base64

`+base64.StdEncoding.EncodeToString([]byte("PNG"))+`
--m
Content-Type: message/rfc822

Subject: nested

nested body
--m--
`))
		if !m.HasText || len(m.Attachments) != 3 {
			t.Fatalf("attachments = %+v", m.Attachments)
		}
		a0, a1, a2 := m.Attachments[0], m.Attachments[1], m.Attachments[2]
		if a0.Index != 0 || a0.ContentType != "application/pdf" || a0.Filename != "report.pdf" || a0.SizeBytes != 7 || a0.Inline {
			t.Errorf("attachment 0 = %+v", a0)
		}
		if a1.Index != 1 || a1.ContentType != "image/png" || !a1.Inline || a1.ContentID != "logo@example.test" || a1.SizeBytes != 3 {
			t.Errorf("attachment 1 = %+v", a1)
		}
		if a2.Index != 2 || a2.ContentType != "message/rfc822" || a2.Filename != "" {
			t.Errorf("attachment 2 = %+v", a2)
		}
	})
}

// U2: header decode.
func TestU2_Headers(t *testing.T) {
	var to []string
	for i := range 101 {
		to = append(to, fmt.Sprintf("u%d@example.test", i))
	}
	var refs []string
	for i := range 101 {
		refs = append(refs, fmt.Sprintf("<r%d@example.test>", i))
	}
	win := "=?windows-1252?Q?caf=E9?="
	iso := "=?ISO-8859-1?Q?na=EFve?="
	utf := "=?UTF-8?B?" + base64.StdEncoding.EncodeToString([]byte("日本語")) + "?="
	m := parse(t, crlf("From: "+utf+" <a@example.test>\nTo: "+strings.Join(to, ", ")+"\nSubject: "+win+" and "+iso+"\n"+
		"In-Reply-To: <p@example.test>\nReferences: "+strings.Join(refs, " ")+"\nAuto-Submitted: auto-replied\n\nx\n"))
	if m.Subject != "café and naïve" {
		t.Errorf("subject = %q", m.Subject)
	}
	if len(m.From) != 1 || m.From[0].Name != "日本語" {
		t.Errorf("from = %+v", m.From)
	}
	if len(m.To) != 100 || len(m.References) != 100 || !m.AutoSubmitted || !m.IsReply || m.InReplyTo != "<p@example.test>" {
		t.Errorf("to = %d, references = %d, auto = %v, reply = %v", len(m.To), len(m.References), m.AutoSubmitted, m.IsReply)
	}
	if got := parse(t, "Auto-Submitted: no\r\n\r\nx").AutoSubmitted; got {
		t.Error("Auto-Submitted: no gave autoSubmitted true")
	}
	m = parse(t, "Subject: a\r\n =?UTF-8?Q?b=0D=0Ac?=\r\n\r\nx")
	if strings.ContainsAny(m.Subject, "\r\n") {
		t.Errorf("the subject has CR or LF: %q", m.Subject)
	}
}

// U2a: field rules.
func TestU2a_FieldRules(t *testing.T) {
	t.Run("no_from", func(t *testing.T) {
		if m := parse(t, "Subject: x\r\n\r\nb"); len(m.From) != 0 {
			t.Errorf("from = %+v", m.From)
		}
	})
	t.Run("broken_from", func(t *testing.T) {
		if m := parse(t, "From: <<<not an address\r\nSubject: x\r\n\r\nb"); len(m.From) != 0 || m.Subject != "x" {
			t.Errorf("message = %+v", m)
		}
	})
	t.Run("one_bad_one_good_mailbox", func(t *testing.T) {
		m := parse(t, "From: \"a b\"@example.test, good@example.test\r\n\r\nb")
		if len(m.From) != 1 || m.From[0].Address != "good@example.test" {
			t.Errorf("from = %+v", m.From)
		}
	})
	t.Run("two_and_101_from", func(t *testing.T) {
		if m := parse(t, "From: a@example.test, b@example.test\r\n\r\nb"); len(m.From) != 2 {
			t.Errorf("from = %+v", m.From)
		}
		var from []string
		for i := range 101 {
			from = append(from, fmt.Sprintf("u%d@example.test", i))
		}
		if m := parse(t, "From: "+strings.Join(from, ", ")+"\r\n\r\nb"); len(m.From) != 100 {
			t.Errorf("from = %d", len(m.From))
		}
	})
	t.Run("subjects", func(t *testing.T) {
		if m := parse(t, "Subject:\r\n\r\nb"); m.Subject != "" {
			t.Errorf("subject = %q", m.Subject)
		}
		m := parse(t, "Subject: "+strings.Repeat("é", 1200)+"\r\n\r\nb")
		if n := utf8.RuneCountInString(m.Subject); n != 998 || !utf8.ValidString(m.Subject) {
			t.Errorf("subject has %d characters", n)
		}
		m = parse(t, "Message-ID: "+strings.Repeat("a", 1000)+"\r\n\r\nb")
		if len(m.MessageID) != 998 {
			t.Errorf("message ID has %d characters", len(m.MessageID))
		}
	})
	t.Run("long_content_type", func(t *testing.T) {
		m := parse(t, "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: application/"+strings.Repeat("x", 300)+
			"\r\nContent-Disposition: attachment\r\n\r\nzz\r\n--b--\r\n")
		if len(m.Attachments) != 1 || m.Attachments[0].ContentType != "application/octet-stream" {
			t.Errorf("attachments = %+v", m.Attachments)
		}
	})
}

// U3: limits.
func TestU3_Limits(t *testing.T) {
	nest := func(depth int) string {
		var b strings.Builder
		b.WriteString("Content-Type: multipart/mixed; boundary=b0\r\n\r\n")
		for i := 0; i < depth; i++ {
			fmt.Fprintf(&b, "--b%d\r\nContent-Type: multipart/mixed; boundary=b%d\r\n\r\n", i, i+1)
		}
		fmt.Fprintf(&b, "--b%d\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment\r\n\r\ndeep\r\n--b%d--\r\n", depth, depth)
		for i := depth - 1; i >= 0; i-- {
			fmt.Fprintf(&b, "--b%d--\r\n", i)
		}
		return b.String()
	}
	if m := parse(t, nest(5)); len(m.Attachments) != 1 {
		t.Errorf("depth 5: attachments = %d, want 1", len(m.Attachments))
	}
	if m := parse(t, nest(11)); len(m.Attachments) != 0 {
		t.Errorf("depth 11: attachments = %d, want 0", len(m.Attachments))
	}
	var b strings.Builder
	b.WriteString("Content-Type: multipart/mixed; boundary=b\r\n\r\n")
	for i := 0; i < 250; i++ {
		fmt.Fprintf(&b, "--b\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment\r\n\r\nx%d\r\n", i)
	}
	b.WriteString("--b--\r\n")
	m := parse(t, b.String())
	if len(m.Attachments) > 200 || len(m.Attachments) < 190 {
		t.Errorf("attachments = %d, want about 200 at most", len(m.Attachments))
	}
	big := "X-Big: " + strings.Repeat("a", 257<<10) + "\r\n\r\nbody"
	if _, err := domain.ParseInbound([]byte(big), domain.DefaultInboundLimits(), nil); !errors.Is(err, domain.ErrInboundUnreadable) {
		t.Errorf("large header block: error = %v, want ErrInboundUnreadable", err)
	}
	if _, err := domain.ParseInbound([]byte("not a header line\r\nanother\r\n\r\nbody"), domain.DefaultInboundLimits(), nil); !errors.Is(err, domain.ErrInboundUnreadable) {
		t.Errorf("broken header block: error = %v, want ErrInboundUnreadable", err)
	}
}

// U4: soft failures.
func TestU4_SoftFailure(t *testing.T) {
	m := parse(t, "Subject: soft\r\nContent-Type: multipart/mixed; boundary=\"b\"\r\n\r\nthis has no boundary line at all\r\n")
	if m.Subject != "soft" || m.HasText || m.HasHTML || len(m.Attachments) != 0 {
		t.Errorf("message = %+v", m)
	}
	m = parse(t, "Content-Type: text/plain; charset=x-unknown\r\n\r\nabc \xff\xfe def")
	if !strings.Contains(m.Text, "\uFFFD") || !utf8.ValidString(m.Text) {
		t.Errorf("text = %q", m.Text)
	}
}

// U5: attachment by index.
func TestU5_AttachmentByIndex(t *testing.T) {
	raw := crlf(simpleHeaders + `Content-Type: multipart/mixed; boundary="m"

--m
Content-Type: application/octet-stream
Content-Disposition: attachment; filename="a.bin"
Content-Transfer-Encoding: base64

` + base64.StdEncoding.EncodeToString([]byte("first")) + `
--m
Content-Type: text/plain
Content-Disposition: attachment; filename="b.txt"
Content-Transfer-Encoding: quoted-printable

caf=C3=A9
--m--
`)
	lim := domain.DefaultInboundLimits()
	data, name, err := domain.InboundAttachment([]byte(raw), 0, lim, nil)
	if err != nil || string(data) != "first" || name != "a.bin" {
		t.Fatalf("index 0: %q %q %v", data, name, err)
	}
	data, name, err = domain.InboundAttachment([]byte(raw), 1, lim, nil)
	if err != nil || strings.TrimSpace(string(data)) != "café" || name != "b.txt" {
		t.Fatalf("index 1: %q %q %v", data, name, err)
	}
	for _, i := range []int{2, 199, -1} {
		if _, _, err := domain.InboundAttachment([]byte(raw), i, lim, nil); !errors.Is(err, domain.ErrAttachmentNotFound) {
			t.Errorf("index %d: error = %v, want ErrAttachmentNotFound", i, err)
		}
	}
}

// U19: the safe name function.
func TestU19_SafeAttachmentName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		index int
		want  string
	}{
		{"../../etc/passwd", 0, "passwd"},
		{`C:\Users\x\evil.exe`, 0, "evil.exe"},
		{"/", 0, "attachment-0"},
		{"résumé.pdf", 3, "résumé.pdf"},
		{"", 1, "attachment-1"},
	} {
		if got := domain.SafeAttachmentName(tc.name, tc.index); got != tc.want {
			t.Errorf("SafeAttachmentName(%q, %d) = %q, want %q", tc.name, tc.index, got, tc.want)
		}
	}
}

// U19a: leading dots, trailing dots and spaces, device names, format characters,
// and long names.
func TestU19a_SafeAttachmentNameEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name  string
		index int
		want  string
	}{
		{".htaccess", 0, "htaccess"},
		{"a.txt. .", 0, "a.txt"},
		{"..", 7, "attachment-7"},
		{"NUL", 4, "attachment-4"},
		{"com1.txt", 5, "attachment-5"},
		{"inv\u202eoice.pdf", 0, "invoice.pdf"},
		{`a"b.html`, 0, "ab.html"},
	} {
		if got := domain.SafeAttachmentName(tc.name, tc.index); got != tc.want {
			t.Errorf("SafeAttachmentName(%q, %d) = %q, want %q", tc.name, tc.index, got, tc.want)
		}
	}
	long := strings.Repeat("a", 254) + ". .x"
	got := domain.SafeAttachmentName(long, 0)
	if n := utf8.RuneCountInString(got); n > 255 || strings.HasSuffix(got, ".") || strings.HasSuffix(got, " ") {
		t.Errorf("long name: %d characters, %q", n, got[len(got)-3:])
	}
}

// U21: each parsed value matches the schema patterns of the contract.
func TestU21_ContractTypes(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Pattern   string `yaml:"pattern"`
				MaxLength int    `yaml:"maxLength"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(openapi.Spec, &doc); err != nil {
		t.Fatal(err)
	}
	pattern := func(name string) *regexp.Regexp {
		t.Helper()
		p := doc.Components.Schemas[name].Pattern
		if p == "" {
			t.Fatalf("the schema %s has no pattern", name)
		}
		return regexp.MustCompile(p)
	}
	headerText, fileName, messageID := pattern("InboundHeaderText"), pattern("InboundFileName"), pattern("MessageIdText")
	ctPattern := regexp.MustCompile(`^[!#$&^_.+0-9a-z-]+/[!#$&^_.+0-9a-z-]+$`)
	raw := crlf("From: \"Mallory\u202e\" <m@example.test>\nSubject: bad\u202e\u2028subject\nMessage-ID: <a\x7fb@example.test>\n" +
		"Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: Text/HTML; charset=utf-8\nContent-Disposition: attachment; filename=\"x\u202e.html\"\nContent-ID: <c200bid>\n\nz\n" +
		"--b\nContent-Type: x/y*z\nContent-Disposition: attachment; filename=\"a\"\n\nz\n--b--\n")
	m := parse(t, raw)
	if !headerText.MatchString(m.Subject) || !headerText.MatchString(m.From[0].Name) {
		t.Errorf("subject = %q, name = %q", m.Subject, m.From[0].Name)
	}
	if !messageID.MatchString(m.MessageID) {
		t.Errorf("message ID = %q", m.MessageID)
	}
	if len(m.Attachments) != 2 {
		t.Fatalf("attachments = %+v", m.Attachments)
	}
	for _, a := range m.Attachments {
		if !ctPattern.MatchString(a.ContentType) || (a.Filename != "" && !fileName.MatchString(a.Filename)) || (a.ContentID != "" && !headerText.MatchString(a.ContentID)) {
			t.Errorf("attachment = %+v", a)
		}
	}
	if m.Attachments[0].ContentType != "text/html" || m.Attachments[1].ContentType != "application/octet-stream" {
		t.Errorf("content types = %q, %q", m.Attachments[0].ContentType, m.Attachments[1].ContentType)
	}
	big := parse(t, "Content-Type: text/plain\r\n\r\n"+strings.Repeat("é", 3<<20))
	if len(big.Text) > 2<<20 || !big.TextTruncated || !utf8.ValidString(big.Text) || utf8.RuneCountInString(big.Text) > 2097152 {
		t.Errorf("text has %d bytes, truncated = %v", len(big.Text), big.TextTruncated)
	}
}

// FuzzParseInbound: the parser never panics. The seed corpus has the messages of
// the cases U1 to U4.
func FuzzParseInbound(f *testing.F) {
	f.Add([]byte(crlf(simpleHeaders + "\nbody\n")))
	f.Add([]byte(crlf(simpleHeaders + "Content-Type: multipart/alternative; boundary=\"b1\"\n\n--b1\nContent-Type: text/plain\n\nx\n--b1\nContent-Type: text/html\n\n<p>\n--b1--\n")))
	f.Add([]byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: multipart/mixed; boundary=c\r\n\r\n--c\r\nContent-Disposition: attachment; filename=\"../a\"\r\n\r\nz\r\n--c--\r\n--b--\r\n"))
	f.Add([]byte("Subject: =?UTF-8?B?!!?=\r\nFrom: <<<\r\n\r\n"))
	f.Add([]byte("Content-Type: multipart/mixed; boundary=\"b\"\r\n\r\nno boundary\r\n"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		m, err := domain.ParseInbound(raw, domain.DefaultInboundLimits(), nil)
		if err != nil {
			return
		}
		if !utf8.ValidString(m.Subject) || !utf8.ValidString(m.Text) || !utf8.ValidString(m.HTML) {
			t.Fatalf("a text value is not UTF-8: %q", m.Subject)
		}
		if len(m.Attachments) > 200 {
			t.Fatalf("attachments = %d", len(m.Attachments))
		}
		for _, a := range m.Attachments {
			if _, _, err := domain.InboundAttachment(raw, a.Index, domain.DefaultInboundLimits(), nil); err != nil {
				t.Fatalf("attachment %d: %v", a.Index, err)
			}
		}
	})
}
