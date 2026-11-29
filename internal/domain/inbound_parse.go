package domain

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrInboundUnreadable means that the header block of the message is not valid.
var ErrInboundUnreadable = errors.New("the inbound message is not readable")

// ErrAttachmentNotFound means that the message has no attachment with the
// index.
var ErrAttachmentNotFound = errors.New("the attachment does not exist")

// ErrAttachmentCorrupt means that the attachment exists, but its transfer
// encoding (base64 or quoted-printable) is not valid. The parser gives no partial
// bytes.
var ErrAttachmentCorrupt = errors.New("the attachment has a body that is not valid")

// InboundLimits are the limits of the parser. They stop a MIME bomb.
type InboundLimits struct {
	// MaxHeaderBytes is the largest header block.
	MaxHeaderBytes int
	// MaxDepth is the deepest level of a part. The top level is 0.
	MaxDepth int
	// MaxParts is the largest number of parts that the parser reads.
	MaxParts int
	// MaxAddresses is the largest number of mailboxes of an address header, and
	// of IDs of the References header.
	MaxAddresses int
	// MaxPartBytes is the largest size of the text and of the HTML part in bytes.
	MaxPartBytes int
}

// DefaultInboundLimits returns the limits of the contract and of the plan.
func DefaultInboundLimits() InboundLimits {
	return InboundLimits{MaxHeaderBytes: 256 << 10, MaxDepth: 10, MaxParts: 200, MaxAddresses: 100, MaxPartBytes: 2 << 20}
}

// CharsetReader gives a reader that decodes a charset to UTF-8. It returns an
// error for a charset that it does not know. A nil CharsetReader means that the
// parser knows only UTF-8, US-ASCII, and ISO-8859-1.
type CharsetReader func(charset string, r io.Reader) (io.Reader, error)

const (
	maxHeaderText = 998
	maxFileName   = 255
	octetStream   = "application/octet-stream"
)

var contentTypePattern = regexp.MustCompile(`^[!#$&^_.+0-9a-z-]+/[!#$&^_.+0-9a-z-]+$`)

// isHeaderTextRune tells whether r is a character that a header text can have.
func isHeaderTextRune(r rune) bool {
	return !unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}

// cutRunes cuts s at n characters. The cut is at a UTF-8 boundary.
func cutRunes(s string, n int) string {
	if len(s) <= n { // a character has at least 1 byte
		return s
	}
	i := 0
	for count := 0; i < len(s) && count < n; count++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:i]
}

// headerText cleans a decoded header text value: it deletes the characters of
// the classes Cc, Cf, Zl, and Zp, and cuts the value at 998 characters.
func headerText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if isHeaderTextRune(r) {
			return r
		}
		return -1
	}, s)
	return cutRunes(strings.TrimSpace(s), maxHeaderText)
}

// idText cleans a message ID: it deletes U+0000 to U+001F and U+007F.
func idText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7F {
			return -1
		}
		return r
	}, s)
	return cutRunes(strings.TrimSpace(s), maxHeaderText)
}

// validMailboxAddress tells whether s is a valid EmailAddress of the contract:
// 3 to 254 characters, no space, and no control character. It also refuses a
// character of the classes Cf, Zl, and Zp, and each other space. A character such
// as U+202E can reverse the text of an address in a user interface.
func validMailboxAddress(s string) bool {
	n := utf8.RuneCountInString(s)
	if n < 3 || n > MaxAddressLength || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7F || !isHeaderTextRune(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// unsafeNameChars are the characters that SafeAttachmentName deletes from a file
// name, in addition to the control and format characters.
const unsafeNameChars = `":<>|?*`

var reservedDeviceNames = func() map[string]bool {
	m := map[string]bool{"con": true, "prn": true, "aux": true, "nul": true}
	for i := range 10 {
		d := string(rune('0' + i))
		m["com"+d], m["lpt"+d] = true, true
	}
	return m
}()

// SafeAttachmentName returns the safe form of a file name that a stranger gave.
// It deletes all text up to the last slash or backslash, each character of the
// classes Cc, Cf, Zl, and Zp, and each of the characters " : < > | ? and *. The
// colon and the other characters have a meaning in a Windows path (a drive, an
// alternate data stream, or a wildcard). It removes leading dots and
// trailing dots and spaces, and cuts the result at 255 characters. The result is
// attachment-<index> if no text remains, if the name is only dots, or if the
// base name is a reserved device name.
func SafeAttachmentName(name string, index int) string {
	fallback := "attachment-" + itoa(index)
	name = strings.ToValidUTF8(name, "�")
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if strings.ContainsRune(unsafeNameChars, r) || !isHeaderTextRune(r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimLeft(name, ".")
	name = strings.TrimRight(name, ". ")
	name = cutRunes(name, maxFileName)
	name = strings.TrimRight(name, ". ")
	if name == "" {
		return fallback
	}
	base, _, _ := strings.Cut(name, ".")
	if reservedDeviceNames[strings.ToLower(strings.TrimRight(base, " "))] {
		return fallback
	}
	return name
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	pos := len(b)
	for ; i > 0; i /= 10 {
		pos--
		b[pos] = byte('0' + i%10)
	}
	return string(b[pos:])
}

// CutText cuts s at max bytes at a UTF-8 boundary. It tells whether it cut.
func CutText(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	i := max
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i], true
}

// headerBlockLen returns the length of the header block of the raw message.
func headerBlockLen(raw []byte) int {
	best := len(raw)
	for _, sep := range []string{"\r\n\r\n", "\n\n"} {
		if i := bytes.Index(raw, []byte(sep)); i >= 0 && i < best {
			best = i
		}
	}
	return best
}

type parser struct {
	lim      InboundLimits
	charsets CharsetReader
	dec      *mime.WordDecoder
	parts    int
	out      *InboundMessage
	// want is the index of the attachment that InboundAttachment wants, or -1.
	want  int
	found []byte
	ok    bool
	name  string
	// corrupt is true if the wanted attachment has a body that the transfer
	// decoder cannot read.
	corrupt bool
}

func newParser(lim InboundLimits, charsets CharsetReader) *parser {
	d := &mime.WordDecoder{}
	if charsets != nil {
		d.CharsetReader = func(cs string, r io.Reader) (io.Reader, error) { return charsets(cs, r) }
	}
	return &parser{lim: lim, charsets: charsets, dec: d, want: -1}
}

func (p *parser) decodeHeader(s string) string {
	if v, err := p.dec.DecodeHeader(s); err == nil {
		return v
	}
	return s
}

func (p *parser) mailboxes(values []string) []InboundMailbox {
	if len(values) == 0 {
		return nil
	}
	ap := mail.AddressParser{WordDecoder: p.dec}
	var out []InboundMailbox
	for _, v := range values {
		list, err := ap.ParseList(v)
		if err != nil {
			// One bad address must not delete the others (decision D10). Read each
			// address of the value on its own.
			list = nil
			for _, part := range splitAddressList(v) {
				if l, err := ap.ParseList(part); err == nil {
					list = append(list, l...)
				}
			}
		}
		for _, a := range list {
			if !validMailboxAddress(a.Address) {
				continue
			}
			out = append(out, InboundMailbox{Address: a.Address, Name: headerText(a.Name)})
			if len(out) >= p.lim.MaxAddresses {
				return out
			}
		}
	}
	return out
}

// splitAddressList splits an address header value at the commas that are not in a
// quoted string, a comment, or an angle bracket address.
func splitAddressList(s string) []string {
	var out []string
	var quoted, escaped bool
	var comment, angle, start int
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case c == '\\' && (quoted || comment > 0):
			escaped = true
		case quoted:
			quoted = c != '"'
		case c == '"' && comment == 0:
			quoted = true
		case c == '(':
			comment++
		case c == ')' && comment > 0:
			comment--
		case comment > 0:
		case c == '<':
			angle++
		case c == '>' && angle > 0:
			angle--
		case c == ',' && angle == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// ParseInbound parses a raw RFC 5322 message. It returns ErrInboundUnreadable
// only if the header block is not valid: net/mail cannot read it, or it is larger
// than the limit. A broken address header, a broken date, and a broken body do
// not give an error. The result has no value for a field that the message has not
// or that is not valid.
func ParseInbound(raw []byte, lim InboundLimits, charsets CharsetReader) (InboundMessage, error) {
	p := newParser(lim, charsets)
	if err := p.run(raw); err != nil {
		return InboundMessage{}, err
	}
	return *p.out, nil
}

// InboundAttachment returns the decoded bytes and the safe file name of the
// attachment with the index. It returns ErrAttachmentNotFound if the message has
// no such attachment, and ErrAttachmentCorrupt if the body of the attachment is
// not valid base64 or quoted-printable text. The file name is empty if the part
// has no name. Use the same charsets as ParseInbound, so that the file name is the
// name in the parsed message.
func InboundAttachment(raw []byte, index int, lim InboundLimits, charsets CharsetReader) ([]byte, string, error) {
	if index < 0 {
		return nil, "", ErrAttachmentNotFound
	}
	p := newParser(lim, charsets)
	p.want = index
	if err := p.run(raw); err != nil {
		return nil, "", err
	}
	if !p.ok {
		return nil, "", ErrAttachmentNotFound
	}
	if p.corrupt {
		return nil, "", ErrAttachmentCorrupt
	}
	return p.found, p.name, nil
}

func (p *parser) run(raw []byte) error {
	if headerBlockLen(raw) > p.lim.MaxHeaderBytes {
		return ErrInboundUnreadable
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return ErrInboundUnreadable
	}
	h := textproto.MIMEHeader(msg.Header)
	out := &InboundMessage{}
	p.out = out
	out.From = p.mailboxes(h.Values("From"))
	out.Sender = p.mailboxes(h.Values("Sender"))
	out.ReplyTo = p.mailboxes(h.Values("Reply-To"))
	out.To = p.mailboxes(h.Values("To"))
	out.Cc = p.mailboxes(h.Values("Cc"))
	out.Subject = headerText(p.decodeHeader(h.Get("Subject")))
	if t, err := msg.Header.Date(); err == nil {
		t = t.UTC()
		out.Date = &t
	}
	out.MessageID = idText(h.Get("Message-Id"))
	out.InReplyTo = idText(h.Get("In-Reply-To"))
	for _, id := range strings.Fields(strings.Join(h.Values("References"), " ")) {
		if id = idText(id); id != "" {
			out.References = append(out.References, id)
		}
		if len(out.References) >= p.lim.MaxAddresses {
			break
		}
	}
	out.IsReply = strings.TrimSpace(h.Get("In-Reply-To")) != "" || strings.TrimSpace(h.Get("References")) != ""
	if v := h.Get("Auto-Submitted"); strings.TrimSpace(v) != "" {
		first, _, _ := strings.Cut(v, ";")
		out.AutoSubmitted = !strings.EqualFold(strings.TrimSpace(first), "no")
	}
	p.walk(h, msg.Body, 0)
	return nil
}

// walk reads one part. A multipart part gives its children.
func (p *parser) walk(h textproto.MIMEHeader, body io.Reader, depth int) {
	// Each part counts, also a part below the depth limit. The loop of the parent
	// part then stops after MaxParts parts.
	if p.parts >= p.lim.MaxParts {
		return
	}
	p.parts++
	if depth > p.lim.MaxDepth {
		return
	}
	ctype := h.Get("Content-Type")
	mt, params, err := mime.ParseMediaType(ctype)
	if ctype == "" {
		mt, params, err = "text/plain", map[string]string{}, nil
	}
	if err != nil {
		mt = octetStream
	}
	if strings.HasPrefix(mt, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return
		}
		mr := multipart.NewReader(body, boundary)
		for p.parts < p.lim.MaxParts {
			part, err := mr.NextRawPart()
			if err != nil {
				return
			}
			p.walk(part.Header, part, depth+1)
		}
		return
	}
	p.leaf(h, mt, params, body)
}

func (p *parser) leaf(h textproto.MIMEHeader, mt string, ctParams map[string]string, body io.Reader) {
	disp, dparams, derr := mime.ParseMediaType(h.Get("Content-Disposition"))
	if derr != nil {
		disp, dparams = "", nil
	}
	name := dparams["filename"]
	if name == "" {
		name = ctParams["name"]
	}
	name = p.decodeHeader(name)
	contentID := strings.Trim(strings.TrimSpace(h.Get("Content-Id")), "<>")
	isAttachment := disp == "attachment" || name != ""
	if !isAttachment {
		switch {
		case mt == "text/plain" && !p.out.HasText:
			p.out.HasText = true
			p.out.Text, p.out.TextTruncated = p.readText(h, ctParams, body)
			return
		case mt == "text/html" && !p.out.HasHTML:
			p.out.HasHTML = true
			p.out.HTML, p.out.HTMLTruncated = p.readText(h, ctParams, body)
			return
		}
	}
	index := len(p.out.Attachments)
	ctype := mt
	if n := len(ctype); !contentTypePattern.MatchString(ctype) || n < 3 || n > 255 {
		ctype = octetStream
	}
	info := InboundAttachmentInfo{Index: index, ContentType: ctype, ContentID: headerText(contentID)}
	if name != "" {
		info.Filename = SafeAttachmentName(name, index)
	}
	info.Inline = strings.EqualFold(disp, "inline") && contentID != ""
	r := transferDecode(h.Get("Content-Transfer-Encoding"), body)
	// A body that the decoder cannot read gives the size of the bytes that it
	// decoded. The download of such an attachment gives an error, not a partial
	// file.
	if p.want == index {
		data, _ := io.ReadAll(r)
		p.found, p.name, p.ok = data, info.Filename, true
		p.corrupt = r.decodeFailed()
		info.SizeBytes = int64(len(data))
	} else {
		n, _ := io.Copy(io.Discard, r)
		info.SizeBytes = n
	}
	p.out.Attachments = append(p.out.Attachments, info)
}

// readText reads a text part as UTF-8 up to the limit. Invalid bytes give
// U+FFFD. An unknown charset gives UTF-8.
func (p *parser) readText(h textproto.MIMEHeader, params map[string]string, body io.Reader) (string, bool) {
	var r io.Reader = transferDecode(h.Get("Content-Transfer-Encoding"), body)
	cs := strings.ToLower(strings.TrimSpace(params["charset"]))
	switch cs {
	case "", "utf-8", "utf8", "us-ascii", "ascii":
	default:
		if p.charsets != nil {
			if cr, err := p.charsets(cs, r); err == nil {
				r = cr
			}
		}
	}
	data, _ := io.ReadAll(io.LimitReader(r, int64(p.lim.MaxPartBytes)+utf8.UTFMax+1))
	s := strings.ToValidUTF8(string(data), "�")
	s = strings.ReplaceAll(s, "\x00", "")
	return CutText(s, p.lim.MaxPartBytes)
}

// transferDecode decodes the content transfer encoding of a part.
func transferDecode(cte string, r io.Reader) *decodedBody {
	d := &decodedBody{src: &trackedReader{r: r}}
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "base64":
		d.r = base64.NewDecoder(base64.StdEncoding, &whitespaceStripper{r: d.src})
	case "quoted-printable":
		d.r = quotedprintable.NewReader(d.src)
	default:
		d.r = d.src
	}
	return d
}

// trackedReader remembers if the source of a body gave an error.
type trackedReader struct {
	r   io.Reader
	err error
}

func (t *trackedReader) Read(b []byte) (int, error) {
	n, err := t.r.Read(b)
	if err != nil && err != io.EOF && t.err == nil {
		t.err = err
	}
	return n, err
}

// decodedBody is the decoded body of a part. It tells whether a read ended with
// an error of the decoder, and not with an error of the source of the bytes (for
// example a message that stops in the middle of a part).
type decodedBody struct {
	r      io.Reader
	src    *trackedReader
	failed bool
}

func (d *decodedBody) Read(b []byte) (int, error) {
	n, err := d.r.Read(b)
	if err != nil && err != io.EOF && d.src.err == nil {
		d.failed = true
	}
	return n, err
}

func (d *decodedBody) decodeFailed() bool { return d.failed }

// whitespaceStripper removes the white space of a base64 body.
type whitespaceStripper struct{ r io.Reader }

func (w *whitespaceStripper) Read(b []byte) (int, error) {
	for {
		n, err := w.r.Read(b)
		j := 0
		for _, c := range b[:n] {
			if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
				b[j] = c
				j++
			}
		}
		if j > 0 || err != nil {
			return j, err
		}
	}
}
