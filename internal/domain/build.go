package domain

import (
	"bytes"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"time"
)

// ErrBuild is the base of the errors of BuildMessage. The text of an error names
// the field and never has a value of the message, because a value can be an
// address.
var ErrBuild = errors.New("the message cannot be built")

// BuildError is the error of BuildMessage. It names the field and has no value
// of the message. It matches ErrBuild with errors.Is.
type BuildError struct {
	Field string
	Err   error
}

func (e *BuildError) Error() string { return fmt.Sprintf("%s: %s: %s", ErrBuild, e.Field, e.Err) }

// Unwrap returns ErrBuild and the cause.
func (e *BuildError) Unwrap() []error { return []error{ErrBuild, e.Err} }

func buildErr(field string, err error) error { return &BuildError{Field: field, Err: err} }

// BuildViolation makes the violation validation_failed for an error of
// BuildMessage. It returns nil if err is not a BuildError.
func BuildViolation(err error) *Violation {
	var be *BuildError
	if !errors.As(err, &be) {
		return nil
	}
	ptr := map[string]string{
		"from": "/from", "replyTo": "/replyTo", "fromName": "/fromName", "recipient": "/to", "to": "/to",
		"cc": "/cc", "subject": "/content/subject", "inReplyTo": "/threading/inReplyTo", "references": "/threading/references",
		"text": "/content/text", "body": "/content",
	}[be.Field]
	if ptr == "" {
		ptr = "/"
	}
	return newViolation(CodeValidationFailed, []FieldError{{
		Field: ptr, Code: CodeInvalidValue, Message: "The value cannot go in a mail header. A header line has a maximum of 998 octets, with the name of the header.",
	}})
}

// MaxHeaderLine is the largest length of a line in the header, in octets, with
// no CRLF (RFC 5322, section 2.1.1). BuildMessage folds the lines at foldWidth
// where a space allows it.
const (
	MaxHeaderLine = 998
	foldWidth     = 78
)

// foldHeader gives the header line of a name and a value with the folding of
// RFC 5322 (section 2.2.3): a CRLF is put before a space, so that a line has
// foldWidth octets or less where possible. It returns an error if a line is
// longer than MaxHeaderLine octets.
func foldHeader(name, value string) (string, error) {
	value = strings.ReplaceAll(value, "\r\n ", " ")
	value = strings.TrimRight(value, " ")
	var (
		out  strings.Builder
		line = len(name) + 1
		long = line
	)
	out.WriteString(name + ":")
	rest := " " + value
	for rest != "" {
		// A part is the spaces and the word after them.
		i := 0
		for i < len(rest) && rest[i] == ' ' {
			i++
		}
		j := strings.IndexByte(rest[i:], ' ')
		if j < 0 {
			j = len(rest) - i
		}
		part := rest[:i+j]
		rest = rest[i+j:]
		if line > 0 && line+len(part) > foldWidth {
			out.WriteString("\r\n")
			line = 0
		}
		out.WriteString(part)
		line += len(part)
		long = max(long, line)
	}
	out.WriteString("\r\n")
	if long > MaxHeaderLine {
		return "", errHeaderLine
	}
	return out.String(), nil
}

// MessageIDHeaderOf returns the Message-ID header that the service makes for a
// message: "<" + the ID of the message + "@" + the domain of the sender + ">".
// The ID is the same for each attempt.
func MessageIDHeaderOf(m Message) string {
	return "<" + string(m.ID) + "@" + domainOf(string(m.From)) + ">"
}

// HeaderMessageID returns the value of the Message-ID header of RFC 5322 bytes,
// or an empty text if the bytes have no valid header. An adapter uses it to fill
// SendResult.MessageIDHeader.
func HeaderMessageID(raw []byte) string {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(msg.Header.Get("Message-Id"))
}

// BuildMessage builds the RFC 5322 bytes of a message for each provider. The
// message has the headers From, To, Cc, Reply-To, Subject (RFC 2047 for text that
// is not ASCII), Date, Message-ID, MIME-Version, In-Reply-To, and References, and
// a body of the type text/plain, or multipart/alternative with a text part and an
// HTML part. A bcc recipient is not in a header. The envelope has it. Each header
// value passes CheckHeaderValue, so a CR, an LF, or another control character
// gives an error.
func BuildMessage(m Message, now time.Time) ([]byte, error) {
	if err := checkAddressHeader("from", string(m.From)); err != nil {
		return nil, err
	}
	var to, cc []string
	for _, r := range m.Recipients {
		if err := checkAddressHeader("recipient", string(r.Address)); err != nil {
			return nil, err
		}
		switch r.Kind {
		case KindTo:
			to = append(to, string(r.Address))
		case KindCc:
			cc = append(cc, string(r.Address))
		}
	}
	if len(to) == 0 {
		return nil, buildErr("to", errors.New("the message has no to recipient"))
	}
	if m.ReplyTo != "" {
		if err := checkAddressHeader("replyTo", string(m.ReplyTo)); err != nil {
			return nil, err
		}
	}
	if m.FromName != "" {
		if err := CheckHeaderValue(m.FromName); err != nil {
			return nil, buildErr("fromName", err)
		}
	}
	if err := CheckHeaderValue(m.Subject); err != nil {
		return nil, buildErr("subject", err)
	}
	if m.InReplyTo != "" {
		if err := CheckHeaderValue(m.InReplyTo); err != nil {
			return nil, buildErr("inReplyTo", err)
		}
	}
	for _, ref := range m.References {
		if err := CheckHeaderValue(ref); err != nil {
			return nil, buildErr("references", err)
		}
	}
	messageID := MessageIDHeaderOf(m)
	if err := CheckHeaderValue(messageID); err != nil || strings.ContainsAny(messageID[1:len(messageID)-1], "<> ") {
		return nil, buildErr("messageId", errors.New("the Message-ID is not valid"))
	}

	var buf bytes.Buffer
	var headerErr error
	h := func(field, name, value string) {
		line, err := foldHeader(name, value)
		if err != nil && headerErr == nil {
			headerErr = buildErr(field, err)
		}
		buf.WriteString(line)
	}
	from := mail.Address{Name: m.FromName, Address: string(m.From)}
	h("from", "From", from.String())
	h("to", "To", strings.Join(to, ", "))
	if len(cc) > 0 {
		h("cc", "Cc", strings.Join(cc, ", "))
	}
	if m.ReplyTo != "" {
		h("replyTo", "Reply-To", string(m.ReplyTo))
	}
	h("subject", "Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	h("date", "Date", now.UTC().Format(time.RFC1123Z))
	h("messageId", "Message-ID", messageID)
	if m.InReplyTo != "" {
		h("inReplyTo", "In-Reply-To", m.InReplyTo)
	}
	if len(m.References) > 0 {
		h("references", "References", strings.Join(m.References, " "))
	}
	h("mimeVersion", "MIME-Version", "1.0")
	if headerErr != nil {
		return nil, headerErr
	}

	if m.HTML == nil {
		h("contentType", "Content-Type", `text/plain; charset="utf-8"`)
		h("contentType", "Content-Transfer-Encoding", "quoted-printable")
		buf.WriteString("\r\n")
		if err := writeQP(&buf, m.Text); err != nil {
			return nil, buildErr("text", err)
		}
		return buf.Bytes(), nil
	}
	mw := multipart.NewWriter(&buf)
	h("contentType", "Content-Type", `multipart/alternative; boundary="`+mw.Boundary()+`"`)
	buf.WriteString("\r\n")
	for _, part := range []struct{ typ, body string }{{"text/plain", m.Text}, {"text/html", *m.HTML}} {
		pw, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.typ + `; charset="utf-8"`},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return nil, buildErr("body", err)
		}
		if err := writeQP(pw, part.body); err != nil {
			return nil, buildErr("body", err)
		}
	}
	if err := mw.Close(); err != nil {
		return nil, buildErr("body", err)
	}
	return buf.Bytes(), nil
}

func writeQP(w interface{ Write([]byte) (int, error) }, s string) error {
	qp := quotedprintable.NewWriter(w)
	if _, err := qp.Write([]byte(s)); err != nil {
		return err
	}
	return qp.Close()
}

// checkAddressHeader checks an address that goes into a header. The address has
// no control character and no space, and it is one plain address.
func checkAddressHeader(field, a string) error {
	if err := CheckHeaderValue(a); err != nil {
		return buildErr(field, err)
	}
	if errs := CheckAddress("/"+field, a); len(errs) > 0 {
		return buildErr(field, errors.New("the address is not valid"))
	}
	return nil
}
