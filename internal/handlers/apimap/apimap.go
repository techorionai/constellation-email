// Package apimap maps domain values to the types of the contract.
package apimap

import (
	"fmt"

	"github.com/google/uuid"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/handlers/http/gen"
	"github.com/techorionai/constellation-email/internal/ports/inbound"
)

func parseID(kind, id string) (uuid.UUID, error) {
	u, err := uuid.Parse(id)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("the ID of a %s is not a UUID: %w", kind, err)
	}
	return u, nil
}

// Template maps a template to the type of the contract. It returns an error if
// the ID is not a UUID.
func Template(t domain.Template) (gen.Template, error) {
	id, err := parseID("template", t.ID)
	if err != nil {
		return gen.Template{}, err
	}
	vars := make([]gen.TemplateVariable, 0, len(t.Variables))
	for _, v := range t.Variables {
		vars = append(vars, gen.TemplateVariable{Name: v.Name, Required: v.Required})
	}
	return gen.Template{
		Id: id, Key: t.Key, Description: t.Description, Subject: t.Subject, Text: t.Text, Html: t.HTML,
		Variables: vars, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}, nil
}

// SenderRule maps a sender rule to the type of the contract.
func SenderRule(r domain.SenderRule) (gen.SenderRule, error) {
	id, err := parseID("sender rule", r.ID)
	if err != nil {
		return gen.SenderRule{}, err
	}
	return gen.SenderRule{Id: id, App: r.App, Kind: gen.SenderRuleKind(r.Kind), Value: r.Value, CreatedAt: r.CreatedAt}, nil
}

// Suppression maps a suppression to the type of the contract.
func Suppression(s domain.Suppression) (gen.Suppression, error) {
	id, err := parseID("suppression", s.ID)
	if err != nil {
		return gen.Suppression{}, err
	}
	out := gen.Suppression{Id: id, Address: s.Address, Reason: gen.SuppressionReason(s.Reason), CreatedAt: s.CreatedAt}
	if s.MessageID != "" {
		mid, err := parseID("message", s.MessageID)
		if err != nil {
			return gen.Suppression{}, err
		}
		out.MessageId = &mid
	}
	return out, nil
}

// Message maps a message to the type of the contract. It has the metadata and the
// status of each recipient. It has no subject, no text, no HTML, and no template
// variables. A recipient has no bounce type, because this version gets no
// delivery notification.
func Message(m domain.Message) (gen.Message, error) {
	id, err := parseID("message", string(m.ID))
	if err != nil {
		return gen.Message{}, err
	}
	recipients := make([]gen.MessageRecipient, 0, len(m.Recipients))
	for _, r := range m.Recipients {
		recipients = append(recipients, gen.MessageRecipient{
			Address: string(r.Address), Kind: gen.RecipientKind(r.Kind), Status: gen.RecipientStatus(r.State),
		})
	}
	out := gen.Message{
		Attempts:  int32(m.Attempts), //nolint:gosec // The attempts are a small number.
		CreatedAt: m.CreatedAt, From: string(m.From), Id: id, Recipients: recipients, SendAt: m.SendAt,
		SenderApp: m.SenderApp, SentAt: m.SentAt, Status: gen.MessageStatus(m.State), UpdatedAt: m.UpdatedAt,
	}
	if m.FailureCode != "" {
		code := gen.EmailFailureCode(m.FailureCode)
		out.FailureCode = &code
	}
	if m.TemplateKey != "" {
		key := m.TemplateKey
		out.TemplateKey = &key
	}
	// The header is present only after the provider accepted the message. A stored
	// header with no acceptance, for example after a full rejection at RCPT, gives
	// no field. The value is the stored value, with no fallback.
	if m.MessageIDHeader != "" && m.SentAt != nil {
		header := m.MessageIDHeader
		out.MessageIdHeader = &header
	}
	return out, nil
}

func mailboxes(in []domain.InboundMailbox) *[]gen.InboundAddress {
	if len(in) == 0 {
		return nil
	}
	out := make([]gen.InboundAddress, 0, len(in))
	for _, m := range in {
		a := gen.InboundAddress{Address: m.Address}
		if m.Name != "" {
			name := m.Name
			a.Name = &name
		}
		out = append(out, a)
	}
	return &out
}

func textPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func verdicts(v domain.Verdicts) gen.InboundVerdicts {
	v = v.Normalize()
	return gen.InboundVerdicts{
		Spam: gen.InboundVerdict(v.Spam), Virus: gen.InboundVerdict(v.Virus), Spf: gen.InboundVerdict(v.SPF),
		Dkim: gen.InboundVerdict(v.DKIM), Dmarc: gen.InboundVerdict(v.DMARC),
	}
}

// InboundMessage maps a stored inbound message to the type of the contract.
func InboundMessage(m inbound.Message) (gen.InboundMessage, error) {
	id, err := parseID("inbound message", m.ID)
	if err != nil {
		return gen.InboundMessage{}, err
	}
	p := m.Parsed
	recipients := make([]gen.EmailAddress, 0, len(m.Recipients))
	for _, a := range m.Recipients {
		recipients = append(recipients, string(a))
	}
	atts := make([]gen.InboundAttachment, 0, len(p.Attachments))
	for _, a := range p.Attachments {
		item := gen.InboundAttachment{
			ContentType: a.ContentType, Index: int32(a.Index), Inline: a.Inline, SizeBytes: a.SizeBytes, //nolint:gosec // The index is a maximum of 199.
			ContentId: textPtr(a.ContentID), Filename: textPtr(a.Filename),
		}
		atts = append(atts, item)
	}
	from := []gen.InboundAddress{}
	if f := mailboxes(p.From); f != nil {
		from = *f
	}
	out := gen.InboundMessage{
		Attachments: atts, AutoSubmitted: p.AutoSubmitted, From: from, HtmlTruncated: p.HTMLTruncated, Id: id,
		ReceivedAt: m.ReceivedAt, Recipients: recipients, SizeBytes: m.SizeBytes, TextTruncated: p.TextTruncated,
		Verdicts: verdicts(m.Verdicts), Cc: mailboxes(p.Cc), To: mailboxes(p.To), ReplyTo: mailboxes(p.ReplyTo),
		Sender: mailboxes(p.Sender), Subject: textPtr(p.Subject), InReplyTo: textPtr(p.InReplyTo),
		MessageIdHeader: textPtr(p.MessageID), Date: p.Date,
	}
	if p.HasText {
		t := p.Text
		out.Text = &t
	}
	if p.HasHTML {
		h := p.HTML
		out.Html = &h
	}
	if len(p.References) > 0 {
		refs := append([]string(nil), p.References...)
		out.References = &refs
	}
	return out, nil
}

// InboundSummary maps an item of the list to the type of the contract.
func InboundSummary(s inbound.Summary) (gen.InboundMessageSummary, error) {
	id, err := parseID("inbound message", s.ID)
	if err != nil {
		return gen.InboundMessageSummary{}, err
	}
	return gen.InboundMessageSummary{
		AttachmentCount: int32(s.AttachmentCount), AutoSubmitted: s.AutoSubmitted, Id: id, IsReply: s.IsReply, //nolint:gosec // At most 200.
		ReceivedAt: s.ReceivedAt, RecipientCount: int32(s.RecipientCount), SizeBytes: s.SizeBytes, //nolint:gosec // At most 100.
		Verdicts: verdicts(s.Verdicts),
	}, nil
}
