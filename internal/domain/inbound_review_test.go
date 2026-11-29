package domain_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/techorionai/constellation-email/internal/domain"
)

// R7: an address with a character of the classes Cf, Zl, or Zp, or a space that is
// not U+0020, is dropped. A good address next to it stays.
func TestR7_AddressSpoofingCharacters(t *testing.T) {
	for name, bad := range map[string]string{
		"right-to-left override": "support@\u202emoc.knab.attacker.test",
		"zero width space":       "a\u200b@example.test",
		"line separator":         "a\u2028@example.test",
		"no-break space":         "a\u00a0@example.test",
		"C1 control":             "a\u0085@example.test",
	} {
		m := parse(t, "From: <"+bad+">, ok@example.test\r\nSubject: x\r\n\r\nbody")
		if len(m.From) != 1 || m.From[0].Address != "ok@example.test" {
			t.Errorf("%s: from = %+v, want only ok@example.test", name, m.From)
		}
	}
	m := parse(t, "From: <jörg@exämple.test>\r\n\r\nbody")
	if len(m.From) != 1 {
		t.Errorf("an address with letters outside ASCII: from = %+v, want 1", m.From)
	}
}

// R8: the safe name has none of the characters that have a meaning in a Windows
// path.
func TestR8_SafeNameWindowsCharacters(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"C:evil.exe", "Cevil.exe"},
		{"report.pdf:hidden", "report.pdfhidden"},
		{"a<b>c|d?e*f.txt", "abcdef.txt"},
		{"::$DATA", "$DATA"},
		{"::", "attachment-2"},
	} {
		got := domain.SafeAttachmentName(tc.name, 2)
		if got != tc.want {
			t.Errorf("SafeAttachmentName(%q) = %q, want %q", tc.name, got, tc.want)
		}
		if strings.ContainsAny(got, `:<>|?*"`) {
			t.Errorf("SafeAttachmentName(%q) = %q has an unsafe character", tc.name, got)
		}
	}
}

// R9: each part counts, also a part below the depth limit. The parts below the
// depth limit use the part budget, so the loop stops after MaxParts parts and the
// parser does not read an unlimited number of them. The attachment after the deep
// part is the proof: the budget is spent, so the parser does not reach it.
func TestR9_PartsBelowTheDepthLimitCount(t *testing.T) {
	var b strings.Builder
	b.WriteString("Content-Type: multipart/mixed; boundary=b0\r\n\r\n")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&b, "--b%d\r\nContent-Type: multipart/mixed; boundary=b%d\r\n\r\n", i, i+1)
	}
	for range 300 {
		b.WriteString("--b10\r\nContent-Type: text/plain\r\n\r\nx\r\n")
	}
	b.WriteString("--b10--\r\n--b0\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment\r\n\r\nPDF\r\n--b0--\r\n")
	m := parse(t, b.String())
	if len(m.Attachments) != 0 {
		t.Errorf("attachments = %d, want 0 (the parts below the depth limit used the part budget)", len(m.Attachments))
	}
}

// R14: the attachment file name of getAttachment uses the same charset reader as
// the parse, so the 2 names are equal.
func TestR14_AttachmentNameCharset(t *testing.T) {
	raw := "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: application/pdf\r\n" +
		"Content-Disposition: attachment; filename=\"=?windows-1252?Q?r=E9sum=E9.pdf?=\"\r\n\r\nPDF\r\n--b--\r\n"
	m := parse(t, raw)
	if len(m.Attachments) != 1 || m.Attachments[0].Filename != "résumé.pdf" {
		t.Fatalf("attachments = %+v", m.Attachments)
	}
	_, name, err := domain.InboundAttachment([]byte(raw), 0, domain.DefaultInboundLimits(), testCharsets)
	if err != nil || name != m.Attachments[0].Filename {
		t.Errorf("name = %q, %v, want %q", name, err, m.Attachments[0].Filename)
	}
}

// R15: one bad address does not delete the good addresses of the header.
func TestR15_OneBadAddress(t *testing.T) {
	for name, tc := range map[string]struct {
		header string
		want   []string
	}{
		"bad in the middle": {"To: a@example.test, not an address, c@example.test", []string{"a@example.test", "c@example.test"}},
		"bad first":         {"To: <>, b@example.test", []string{"b@example.test"}},
		"quoted comma":      {`To: "Doe, Jane" <j@example.test>, [bad, c@example.test`, []string{"j@example.test", "c@example.test"}},
		"two headers":       {"To: a@example.test\r\nTo: [bad, b@example.test", []string{"a@example.test", "b@example.test"}},
		"all bad":           {"To: <<<", nil},
	} {
		m := parse(t, tc.header+"\r\n\r\nbody")
		var got []string
		for _, a := range m.To {
			got = append(got, a.Address)
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: to = %v, want %v", name, got, tc.want)
		}
	}
}

// R16: a body that the transfer decoder cannot read gives the size of the decoded
// bytes, and the download gives an error and no partial bytes.
func TestR16_CorruptTransferEncoding(t *testing.T) {
	for name, enc := range map[string]struct{ cte, body string }{
		"base64":           {"base64", "QUJD*GVm"},
		"quoted-printable": {"quoted-printable", "abc\x01def"},
	} {
		raw := "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: application/pdf\r\nContent-Transfer-Encoding: " +
			enc.cte + "\r\nContent-Disposition: attachment; filename=\"a.pdf\"\r\n\r\n" + enc.body + "\r\n--b--\r\n"
		m := parse(t, raw)
		if len(m.Attachments) != 1 {
			t.Fatalf("%s: attachments = %+v", name, m.Attachments)
		}
		data, _, err := domain.InboundAttachment([]byte(raw), 0, domain.DefaultInboundLimits(), nil)
		if !errors.Is(err, domain.ErrAttachmentCorrupt) || data != nil {
			t.Errorf("%s: download = %q, %v, want ErrAttachmentCorrupt and no bytes", name, data, err)
		}
	}
	// A valid body and a message that stops in the middle of a part are not
	// corrupt.
	ok := "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: application/pdf\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment\r\n\r\nQUJD\r\n--b--\r\n"
	if data, _, err := domain.InboundAttachment([]byte(ok), 0, domain.DefaultInboundLimits(), nil); err != nil || string(data) != "ABC" {
		t.Errorf("valid base64: %q, %v", data, err)
	}
	cut := "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment\r\n\r\npartial"
	if _, _, err := domain.InboundAttachment([]byte(cut), 0, domain.DefaultInboundLimits(), nil); errors.Is(err, domain.ErrAttachmentCorrupt) {
		t.Errorf("a cut message is not a transfer encoding error: %v", err)
	}
}
