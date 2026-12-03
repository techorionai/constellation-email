package commands

import (
	"context"
	"errors"
	"fmt"

	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/transaction"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/senderrules"
)

// SenderRuleDeps are the dependencies of the sender rule commands.
type SenderRuleDeps struct {
	Base
	Repo senderrules.Repository
}

func (d *SenderRuleDeps) check() error {
	if d.Repo == nil {
		return errors.New("make the sender rule command: the repository is required")
	}
	return d.Base.check()
}

func (d SenderRuleDeps) failure(ctx context.Context, err error) error {
	return d.Base.failure(ctx, "sender rule", err, errors.Is(err, senderrules.ErrUnavailable) || d.Repo.Unavailable(err))
}

// ruleDetails gives the details of the audit entry of a rule. The value is an
// address for the kind address, and an address is personal data. Thus the
// details have the value only for the kind domain.
func ruleDetails(r domain.SenderRule, origin string) map[string]any {
	d := map[string]any{"ruleId": r.ID, "app": r.App, "kind": r.Kind}
	if r.Kind == domain.KindDomain {
		d["value"] = r.Value
	}
	if origin != "" {
		d["origin"] = origin
	}
	return d
}

// CreateSenderRule is the command that creates a sender rule.
type CreateSenderRule struct {
	Input domain.NewSenderRuleInput
	// Principal is the caller.
	Principal auth.Principal
	// Origin tells where the call comes from, for example "cli". It goes in the
	// details of the audit entry. It is empty for the API.
	Origin string
}

// CreateSenderRuleHandler runs CreateSenderRule.
type CreateSenderRuleHandler struct {
	d       SenderRuleDeps
	created metric.Int64Counter
}

// NewCreateSenderRule makes the handler.
func NewCreateSenderRule(d SenderRuleDeps) (*CreateSenderRuleHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	created, err := otel.Meter("email").Int64Counter("constellation.email.sender_rules.created",
		metric.WithUnit("{rule}"),
		metric.WithDescription("Sender rules that the service created."))
	if err != nil {
		return nil, fmt.Errorf("make the sender rule counter: %w", err)
	}
	return &CreateSenderRuleHandler{d: d, created: created}, nil
}

// Execute checks the input, then stores the rule and the audit entry in one
// transaction. The value is stored in lower case.
func (h *CreateSenderRuleHandler) Execute(ctx context.Context, cmd CreateSenderRule) (domain.SenderRule, error) {
	refuse := func(code string) {
		h.d.refuse(ctx, cmd.Principal, ActionSenderRuleCreate, "", "", code, "Sender rule create refused")
	}
	input, v := cmd.Input.Validate()
	if v != nil {
		refuse(v.Code)
		return domain.SenderRule{}, violation(v)
	}
	id, err := h.d.NewID()
	if err != nil {
		return domain.SenderRule{}, fmt.Errorf("make the sender rule ID: %w", err)
	}
	now := timestamp(h.d.Now)
	r := domain.SenderRule{ID: id, App: input.App, Kind: input.Kind, Value: input.Value, CreatedAt: now}
	err = h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := h.d.Repo.Insert(ctx, r); err != nil {
			return err
		}
		return h.d.writeAudit(ctx, audit.Entry{
			Action:  ActionSenderRuleCreate,
			Target:  &audit.Target{Type: TargetSenderRule, ID: r.ID},
			Summary: "Sender rule created",
			Details: ruleDetails(r, cmd.Origin),
			Time:    now,
		})
	}, transaction.Name("create_sender_rule"))
	switch {
	case errors.Is(err, senderrules.ErrExists):
		refuse(CodeSenderRuleExists)
		return domain.SenderRule{}, apperrors.NewConflict(CodeSenderRuleExists, "This sender rule exists.")
	case err != nil:
		return domain.SenderRule{}, h.d.failure(ctx, err)
	}
	h.created.Add(context.WithoutCancel(ctx), 1)
	return r, nil
}

// DeleteSenderRule is the command that deletes a sender rule.
type DeleteSenderRule struct {
	// ID is the ID of the rule, in lower case text form.
	ID string
	// Principal is the caller.
	Principal auth.Principal
	// Origin tells where the call comes from, for example "cli". It goes in the
	// details of the audit entry. It is empty for the API.
	Origin string
}

// DeleteSenderRuleHandler runs DeleteSenderRule.
type DeleteSenderRuleHandler struct{ d SenderRuleDeps }

// NewDeleteSenderRule makes the handler.
func NewDeleteSenderRule(d SenderRuleDeps) (*DeleteSenderRuleHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &DeleteSenderRuleHandler{d: d}, nil
}

// Execute removes the rule and writes the audit entry in one transaction.
func (h *DeleteSenderRuleHandler) Execute(ctx context.Context, cmd DeleteSenderRule) error {
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		r, err := h.d.Repo.Delete(ctx, cmd.ID)
		if err != nil {
			return err
		}
		return h.d.writeAudit(ctx, audit.Entry{
			Action:  ActionSenderRuleDelete,
			Target:  &audit.Target{Type: TargetSenderRule, ID: r.ID},
			Summary: "Sender rule deleted",
			Details: ruleDetails(r, cmd.Origin),
			Time:    timestamp(h.d.Now),
		})
	}, transaction.Name("delete_sender_rule"))
	switch {
	case errors.Is(err, senderrules.ErrNotFound):
		h.d.refuse(ctx, cmd.Principal, ActionSenderRuleDelete, TargetSenderRule, cmd.ID, CodeSenderRuleNotFound, "Sender rule delete refused")
		return apperrors.NewNotFound(CodeSenderRuleNotFound, "The sender rule does not exist.")
	case err != nil:
		return h.d.failure(ctx, err)
	}
	return nil
}
