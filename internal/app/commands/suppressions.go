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
	"github.com/techorionai/constellation-email/internal/ports/suppressions"
)

// SuppressionDeps are the dependencies of the suppression commands.
type SuppressionDeps struct {
	Base
	Repo suppressions.Repository
}

func (d *SuppressionDeps) check() error {
	if d.Repo == nil {
		return errors.New("make the suppression command: the repository is required")
	}
	return d.Base.check()
}

func (d SuppressionDeps) failure(ctx context.Context, err error) error {
	return d.Base.failure(ctx, "suppression", err, errors.Is(err, suppressions.ErrUnavailable) || d.Repo.Unavailable(err))
}

// suppressionDetails gives the details of the audit entry of a suppression. The
// details have the ID and the reason. They never have the address, because an
// address is personal data.
func suppressionDetails(s domain.Suppression) map[string]any {
	return map[string]any{"suppressionId": s.ID, "reason": s.Reason}
}

// CreateSuppression is the command that creates a manual suppression.
type CreateSuppression struct {
	Input domain.NewSuppressionInput
	// Principal is the caller.
	Principal auth.Principal
}

// CreateSuppressionHandler runs CreateSuppression.
type CreateSuppressionHandler struct {
	d       SuppressionDeps
	created metric.Int64Counter
}

// NewCreateSuppression makes the handler.
func NewCreateSuppression(d SuppressionDeps) (*CreateSuppressionHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	created, err := otel.Meter("email").Int64Counter("constellation.email.suppressions.created",
		metric.WithUnit("{suppression}"),
		metric.WithDescription("Suppressions that a caller created."))
	if err != nil {
		return nil, fmt.Errorf("make the suppression counter: %w", err)
	}
	return &CreateSuppressionHandler{d: d, created: created}, nil
}

// Execute checks the address, then stores the suppression with the reason
// manual and the audit entry in one transaction.
func (h *CreateSuppressionHandler) Execute(ctx context.Context, cmd CreateSuppression) (domain.Suppression, error) {
	refuse := func(code string) {
		h.d.refuse(ctx, cmd.Principal, ActionSuppressionCreate, "", "", code, "Suppression create refused")
	}
	if v := cmd.Input.Validate(); v != nil {
		refuse(v.Code)
		return domain.Suppression{}, violation(v)
	}
	id, err := h.d.NewID()
	if err != nil {
		return domain.Suppression{}, fmt.Errorf("make the suppression ID: %w", err)
	}
	now := timestamp(h.d.Now)
	s := domain.Suppression{ID: id, Address: cmd.Input.Address, Reason: domain.ReasonManual, CreatedAt: now}
	err = h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := h.d.Repo.Insert(ctx, s); err != nil {
			return err
		}
		return h.d.writeAudit(ctx, audit.Entry{
			Action:  ActionSuppressionCreate,
			Target:  &audit.Target{Type: TargetSuppression, ID: s.ID},
			Summary: "Suppression created",
			Details: suppressionDetails(s),
			Time:    now,
		})
	}, transaction.Name("create_suppression"))
	switch {
	case errors.Is(err, suppressions.ErrExists):
		refuse(CodeSuppressionExists)
		return domain.Suppression{}, apperrors.NewConflict(CodeSuppressionExists, "This address has a suppression.")
	case err != nil:
		return domain.Suppression{}, h.d.failure(ctx, err)
	}
	h.created.Add(context.WithoutCancel(ctx), 1)
	return s, nil
}

// DeleteSuppression is the command that deletes a suppression.
type DeleteSuppression struct {
	// ID is the ID of the suppression, in lower case text form.
	ID string
	// Principal is the caller.
	Principal auth.Principal
}

// DeleteSuppressionHandler runs DeleteSuppression.
type DeleteSuppressionHandler struct{ d SuppressionDeps }

// NewDeleteSuppression makes the handler.
func NewDeleteSuppression(d SuppressionDeps) (*DeleteSuppressionHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &DeleteSuppressionHandler{d: d}, nil
}

// Execute removes the suppression and writes the audit entry in one
// transaction.
func (h *DeleteSuppressionHandler) Execute(ctx context.Context, cmd DeleteSuppression) error {
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		s, err := h.d.Repo.Delete(ctx, cmd.ID)
		if err != nil {
			return err
		}
		return h.d.writeAudit(ctx, audit.Entry{
			Action:  ActionSuppressionDelete,
			Target:  &audit.Target{Type: TargetSuppression, ID: s.ID},
			Summary: "Suppression deleted",
			Details: suppressionDetails(s),
			Time:    timestamp(h.d.Now),
		})
	}, transaction.Name("delete_suppression"))
	switch {
	case errors.Is(err, suppressions.ErrNotFound):
		h.d.refuse(ctx, cmd.Principal, ActionSuppressionDelete, TargetSuppression, cmd.ID, CodeSuppressionNotFound, "Suppression delete refused")
		return apperrors.NewNotFound(CodeSuppressionNotFound, "The suppression does not exist.")
	case err != nil:
		return h.d.failure(ctx, err)
	}
	return nil
}
