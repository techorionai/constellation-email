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

func buildErr(field string, err error) error {
	return fmt.Errorf("%w: %s: %w", ErrBuild, field, err)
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
	h := func(name, value string) { buf.WriteString(name + ": " + value + "\r\n") }
	from := mail.Address{Name: m.FromName, Address: string(m.From)}
	h("From", from.String())
	h("To", strings.Join(to, ", "))
	if len(cc) > 0 {
		h("Cc", strings.Join(cc, ", "))
	}
	if m.ReplyTo != "" {
		h("Reply-To", string(m.ReplyTo))
	}
	h("Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	h("Date", now.UTC().Format(time.RFC1123Z))
	h("Message-ID", messageID)
	if m.InReplyTo != "" {
		h("In-Reply-To", m.InReplyTo)
	}
	if len(m.References) > 0 {
		h("References", strings.Join(m.References, " "))
	}
	h("MIME-Version", "1.0")

	if m.HTML == nil {
		h("Content-Type", `text/plain; charset="utf-8"`)
		h("Content-Transfer-Encoding", "quoted-printable")
		buf.WriteString("\r\n")
		if err := writeQP(&buf, m.Text); err != nil {
			return nil, buildErr("text", err)
		}
		return buf.Bytes(), nil
	}
	mw := multipart.NewWriter(&buf)
	h("Content-Type", `multipart/alternative; boundary="`+mw.Boundary()+`"`)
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
