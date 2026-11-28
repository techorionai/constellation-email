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
	"github.com/techorionai/constellation-email/internal/ports/templates"
)

// TemplateDeps are the dependencies of the template commands.
type TemplateDeps struct {
	Base
	Repo templates.Repository
}

func (d *TemplateDeps) check() error {
	if d.Repo == nil {
		return errors.New("make the template command: the repository is required")
	}
	return d.Base.check()
}

func (d TemplateDeps) failure(ctx context.Context, err error) error {
	return d.Base.failure(ctx, "template", err, errors.Is(err, templates.ErrUnavailable) || d.Repo.Unavailable(err))
}

func templateNotFound() error {
	return apperrors.NewNotFound(CodeTemplateNotFound, "The template does not exist.")
}

// CreateTemplate is the command that creates a template.
type CreateTemplate struct {
	Input domain.NewTemplateInput
	// Principal is the caller.
	Principal auth.Principal
}

// CreateTemplateHandler runs CreateTemplate.
type CreateTemplateHandler struct {
	d       TemplateDeps
	created metric.Int64Counter
}

// NewCreateTemplate makes the handler.
func NewCreateTemplate(d TemplateDeps) (*CreateTemplateHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	created, err := otel.Meter("email").Int64Counter("constellation.email.templates.created",
		metric.WithUnit("{template}"),
		metric.WithDescription("Templates that the service created."))
	if err != nil {
		return nil, fmt.Errorf("make the template counter: %w", err)
	}
	return &CreateTemplateHandler{d: d, created: created}, nil
}

// Execute checks the input and parses the template, then stores the template
// and the audit entry in one transaction.
func (h *CreateTemplateHandler) Execute(ctx context.Context, cmd CreateTemplate) (domain.Template, error) {
	refuse := func(code string) {
		h.d.refuse(ctx, cmd.Principal, ActionTemplateCreate, "", "", code, "Template create refused")
	}
	if v := cmd.Input.Validate(); v != nil {
		refuse(v.Code)
		return domain.Template{}, violation(v)
	}
	id, err := h.d.NewID()
	if err != nil {
		return domain.Template{}, fmt.Errorf("make the template ID: %w", err)
	}
	now := timestamp(h.d.Now)
	t := domain.Template{
		ID: id, Key: cmd.Input.Key, Description: emptyToNil(cmd.Input.Description), Subject: cmd.Input.Subject,
		Text: cmd.Input.Text, HTML: cmd.Input.HTML, Variables: append([]domain.Variable{}, cmd.Input.Variables...),
		CreatedAt: now, UpdatedAt: now,
	}
	err = h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := h.d.Repo.Insert(ctx, t); err != nil {
			return err
		}
		return h.d.writeAudit(ctx, audit.Entry{
			Action:  ActionTemplateCreate,
			Target:  &audit.Target{Type: TargetTemplate, ID: t.ID},
			Summary: "Template created",
			Details: map[string]any{"key": t.Key},
			Time:    now,
		})
	}, transaction.Name("create_template"))
	switch {
	case errors.Is(err, templates.ErrKeyTaken):
		refuse(CodeTemplateKeyTaken)
		return domain.Template{}, apperrors.NewConflict(CodeTemplateKeyTaken, "Another template has this key.")
	case err != nil:
		return domain.Template{}, h.d.failure(ctx, err)
	}
	h.created.Add(context.WithoutCancel(ctx), 1)
	return t, nil
}

func emptyToNil(s *string) *string {
	if s == nil || *s == "" {
		return nil
	}
	v := *s
	return &v
}

// UpdateTemplate is the command that changes a template.
type UpdateTemplate struct {
	// ID is the ID of the template, in lower case text form.
	ID    string
	Input domain.UpdateTemplateInput
	// Principal is the caller.
	Principal auth.Principal
}

// UpdateTemplateHandler runs UpdateTemplate.
type UpdateTemplateHandler struct{ d TemplateDeps }

// NewUpdateTemplate makes the handler.
func NewUpdateTemplate(d TemplateDeps) (*UpdateTemplateHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &UpdateTemplateHandler{d: d}, nil
}

// errInvalidUpdate carries the failed check out of the transaction.
type errInvalidUpdate struct{ v *domain.Violation }

func (e *errInvalidUpdate) Error() string { return "the update is not valid: " + e.v.Code }

// Execute checks the input against the current template, then changes the
// template and writes the audit entry in one transaction. An update with no real
// change writes no audit entry.
func (h *UpdateTemplateHandler) Execute(ctx context.Context, cmd UpdateTemplate) (domain.Template, error) {
	refuse := func(code string) {
		h.d.refuse(ctx, cmd.Principal, ActionTemplateUpdate, TargetTemplate, cmd.ID, code, "Template update refused")
	}
	if cmd.Input.Empty() {
		refuse(CodeEmptyUpdate)
		return domain.Template{}, apperrors.NewBadRequest(CodeEmptyUpdate, "The request has no field to change.")
	}
	var result domain.Template
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		current, err := h.d.Repo.GetForUpdate(ctx, cmd.ID)
		if err != nil {
			return err
		}
		if v := cmd.Input.Validate(current); v != nil {
			return &errInvalidUpdate{v: v}
		}
		changed := domain.ChangedFields(current, cmd.Input)
		if len(changed) == 0 {
			result = current
			return nil
		}
		updated := current.Apply(cmd.Input)
		updated.UpdatedAt = timestamp(h.d.Now)
		if err := h.d.Repo.Update(ctx, updated); err != nil {
			return err
		}
		if err := h.d.writeAudit(ctx, audit.Entry{
			Action:  ActionTemplateUpdate,
			Target:  &audit.Target{Type: TargetTemplate, ID: updated.ID},
			Summary: "Template updated",
			Details: map[string]any{"templateId": updated.ID, "changedFields": changed},
			Time:    updated.UpdatedAt,
		}); err != nil {
			return err
		}
		result = updated
		return nil
	}, transaction.Name("update_template"))
	var invalid *errInvalidUpdate
	switch {
	case errors.As(err, &invalid):
		refuse(invalid.v.Code)
		return domain.Template{}, violation(invalid.v)
	case errors.Is(err, templates.ErrNotFound):
		refuse(CodeTemplateNotFound)
		return domain.Template{}, templateNotFound()
	case err != nil:
		return domain.Template{}, h.d.failure(ctx, err)
	}
	return result, nil
}

// DeleteTemplate is the command that deletes a template.
type DeleteTemplate struct {
	// ID is the ID of the template, in lower case text form.
	ID string
	// Principal is the caller.
	Principal auth.Principal
}

// DeleteTemplateHandler runs DeleteTemplate.
type DeleteTemplateHandler struct{ d TemplateDeps }

// NewDeleteTemplate makes the handler.
func NewDeleteTemplate(d TemplateDeps) (*DeleteTemplateHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &DeleteTemplateHandler{d: d}, nil
}

// Execute removes the template and writes the audit entry in one transaction. A
// queued message keeps its rendered content, so a delete does not change it.
func (h *DeleteTemplateHandler) Execute(ctx context.Context, cmd DeleteTemplate) error {
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		t, err := h.d.Repo.Delete(ctx, cmd.ID)
		if err != nil {
			return err
		}
		return h.d.writeAudit(ctx, audit.Entry{
			Action:  ActionTemplateDelete,
			Target:  &audit.Target{Type: TargetTemplate, ID: t.ID},
			Summary: "Template deleted",
			Details: map[string]any{"templateId": t.ID, "key": t.Key},
			Time:    timestamp(h.d.Now),
		})
	}, transaction.Name("delete_template"))
	switch {
	case errors.Is(err, templates.ErrNotFound):
		h.d.refuse(ctx, cmd.Principal, ActionTemplateDelete, TargetTemplate, cmd.ID, CodeTemplateNotFound, "Template delete refused")
		return templateNotFound()
	case err != nil:
		return h.d.failure(ctx, err)
	}
	return nil
}
