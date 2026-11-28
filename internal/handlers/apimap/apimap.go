// Package apimap maps domain values to the types of the contract.
package apimap

import (
	"fmt"

	"github.com/google/uuid"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/handlers/http/gen"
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
	return out, nil
}
