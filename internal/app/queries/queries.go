// Package queries holds the use cases that read the email data. A read writes no
// audit entry.
package queries

import (
	"context"
	"errors"

	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inbound"
	"github.com/techorionai/constellation-email/internal/ports/messages"
	"github.com/techorionai/constellation-email/internal/ports/senderrules"
	"github.com/techorionai/constellation-email/internal/ports/suppressions"
	"github.com/techorionai/constellation-email/internal/ports/templates"
)

// Page limits. They are the limits of CursorPageParams in the contract.
const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

// Codes of the Problem of a query.
const (
	CodeTemplateNotFound    = "template_not_found"
	CodeSuppressionNotFound = "suppression_not_found"
	CodeInvalidParameter    = "invalid_parameter"
	CodeInvalidPageToken    = "invalid_page_token"
	CodeInvalidRequest      = "invalid_request"
)

// mapStoreError maps an error of a store.
func mapStoreError(err error) error {
	if errors.Is(err, templates.ErrUnavailable) || errors.Is(err, senderrules.ErrUnavailable) ||
		errors.Is(err, suppressions.ErrUnavailable) || errors.Is(err, messages.ErrUnavailable) || errors.Is(err, inbound.ErrUnavailable) {
		return apperrors.NewUnavailable().WithCause(err)
	}
	return err
}

// pageSize checks the page size. A nil size is the default size.
func pageSize(p *int) (int, error) {
	size := DefaultPageSize
	if p != nil {
		size = *p
	}
	if size < 1 || size > MaxPageSize {
		return 0, apperrors.NewBadRequest(CodeInvalidParameter, "The pageSize is not valid.")
	}
	return size, nil
}

// after reads the token of a list. An empty token gives no position.
func after(op string, f filters, token string) (*position, error) {
	if token == "" {
		return nil, nil
	}
	p, err := decodePageToken(op, f, token)
	if err != nil {
		return nil, apperrors.NewBadRequest(CodeInvalidPageToken, "The page token is not valid.")
	}
	return &p, nil
}

// GetTemplate reads one template.
type GetTemplate struct {
	// ID is the ID of the template, in lower case text form.
	ID string
}

// GetTemplateHandler runs GetTemplate.
type GetTemplateHandler struct{ repo templates.Repository }

// NewGetTemplate makes the handler.
func NewGetTemplate(repo templates.Repository) *GetTemplateHandler {
	return &GetTemplateHandler{repo: repo}
}

// Execute returns the template, or a 404 error.
func (h *GetTemplateHandler) Execute(ctx context.Context, q GetTemplate) (domain.Template, error) {
	t, err := h.repo.Get(ctx, q.ID)
	switch {
	case errors.Is(err, templates.ErrNotFound):
		return domain.Template{}, apperrors.NewNotFound(CodeTemplateNotFound, "The template does not exist.")
	case err != nil:
		return domain.Template{}, mapStoreError(err)
	}
	return t, nil
}

// ListTemplates reads a page of templates, newest first.
type ListTemplates struct {
	// PageSize is nil for the default size.
	PageSize *int
	// PageToken is the token of the previous page, or empty.
	PageToken string
}

// ListTemplatesResult is a page of templates. NextPageToken is empty on the last
// page.
type ListTemplatesResult struct {
	Items         []domain.Template
	NextPageToken string
}

// ListTemplatesHandler runs ListTemplates.
type ListTemplatesHandler struct{ repo templates.Repository }

// NewListTemplates makes the handler.
func NewListTemplates(repo templates.Repository) *ListTemplatesHandler {
	return &ListTemplatesHandler{repo: repo}
}

// Execute returns a page. A page size out of range gives a 400 error with the
// code invalid_parameter. A token that is not valid gives a 400 error with the
// code invalid_page_token.
func (h *ListTemplatesHandler) Execute(ctx context.Context, q ListTemplates) (ListTemplatesResult, error) {
	size, err := pageSize(q.PageSize)
	if err != nil {
		return ListTemplatesResult{}, err
	}
	pos, err := after(OpTemplatesList, filters{}, q.PageToken)
	if err != nil {
		return ListTemplatesResult{}, err
	}
	var cursor *templates.Cursor
	if pos != nil {
		cursor = &templates.Cursor{CreatedAt: pos.CreatedAt, ID: pos.ID}
	}
	items, err := h.repo.List(ctx, cursor, size+1)
	if err != nil {
		return ListTemplatesResult{}, mapStoreError(err)
	}
	res := ListTemplatesResult{Items: items}
	if len(items) > size {
		res.Items = items[:size]
		last := res.Items[size-1]
		res.NextPageToken = encodePageToken(OpTemplatesList, filters{}, position{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	return res, nil
}

// ListSenderRules reads a page of sender rules, newest first.
type ListSenderRules struct {
	// App limits the list to the rules of one app. It is empty for all apps.
	App string
	// PageSize is nil for the default size.
	PageSize *int
	// PageToken is the token of the previous page, or empty.
	PageToken string
}

// ListSenderRulesResult is a page of sender rules.
type ListSenderRulesResult struct {
	Items         []domain.SenderRule
	NextPageToken string
}

// ListSenderRulesHandler runs ListSenderRules.
type ListSenderRulesHandler struct{ repo senderrules.Repository }

// NewListSenderRules makes the handler.
func NewListSenderRules(repo senderrules.Repository) *ListSenderRulesHandler {
	return &ListSenderRulesHandler{repo: repo}
}

// Execute returns a page. The token has the app filter of the request.
func (h *ListSenderRulesHandler) Execute(ctx context.Context, q ListSenderRules) (ListSenderRulesResult, error) {
	size, err := pageSize(q.PageSize)
	if err != nil {
		return ListSenderRulesResult{}, err
	}
	f := filters{App: q.App}
	pos, err := after(OpSenderRulesList, f, q.PageToken)
	if err != nil {
		return ListSenderRulesResult{}, err
	}
	var cursor *senderrules.Cursor
	if pos != nil {
		cursor = &senderrules.Cursor{CreatedAt: pos.CreatedAt, ID: pos.ID}
	}
	items, err := h.repo.List(ctx, senderrules.Filter{App: q.App}, cursor, size+1)
	if err != nil {
		return ListSenderRulesResult{}, mapStoreError(err)
	}
	res := ListSenderRulesResult{Items: items}
	if len(items) > size {
		res.Items = items[:size]
		last := res.Items[size-1]
		res.NextPageToken = encodePageToken(OpSenderRulesList, f, position{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	return res, nil
}

// ListSuppressions reads a page of suppressions, newest first.
type ListSuppressions struct {
	// Reason limits the list to one reason. It is empty for all reasons.
	Reason string
	// PageSize is nil for the default size.
	PageSize *int
	// PageToken is the token of the previous page, or empty.
	PageToken string
}

// ListSuppressionsResult is a page of suppressions.
type ListSuppressionsResult struct {
	Items         []domain.Suppression
	NextPageToken string
}

// ListSuppressionsHandler runs ListSuppressions.
type ListSuppressionsHandler struct{ repo suppressions.Repository }

// NewListSuppressions makes the handler.
func NewListSuppressions(repo suppressions.Repository) *ListSuppressionsHandler {
	return &ListSuppressionsHandler{repo: repo}
}

// Execute returns a page. A reason that is not valid gives a 400 error with the
// code invalid_parameter. The token has the reason filter of the request.
func (h *ListSuppressionsHandler) Execute(ctx context.Context, q ListSuppressions) (ListSuppressionsResult, error) {
	size, err := pageSize(q.PageSize)
	if err != nil {
		return ListSuppressionsResult{}, err
	}
	if q.Reason != "" && !domain.ValidReason(q.Reason) {
		return ListSuppressionsResult{}, apperrors.NewBadRequest(CodeInvalidParameter, "The reason is not valid.")
	}
	f := filters{Reason: q.Reason}
	pos, err := after(OpSuppressionsList, f, q.PageToken)
	if err != nil {
		return ListSuppressionsResult{}, err
	}
	var cursor *suppressions.Cursor
	if pos != nil {
		cursor = &suppressions.Cursor{CreatedAt: pos.CreatedAt, ID: pos.ID}
	}
	items, err := h.repo.List(ctx, suppressions.Filter{Reason: q.Reason}, cursor, size+1)
	if err != nil {
		return ListSuppressionsResult{}, mapStoreError(err)
	}
	res := ListSuppressionsResult{Items: items}
	if len(items) > size {
		res.Items = items[:size]
		last := res.Items[size-1]
		res.NextPageToken = encodePageToken(OpSuppressionsList, f, position{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	return res, nil
}

// LookupSuppression finds the suppression of one address. The match is exact
// and has no case.
type LookupSuppression struct {
	Address string
}

// LookupSuppressionHandler runs LookupSuppression.
type LookupSuppressionHandler struct{ repo suppressions.Repository }

// NewLookupSuppression makes the handler.
func NewLookupSuppression(repo suppressions.Repository) *LookupSuppressionHandler {
	return &LookupSuppressionHandler{repo: repo}
}

// Execute returns the suppression, a 400 error with the code invalid_request for
// an address that is not a plain address, or a 404 error. The errors have no
// value of the request. A lookup is a read, so it writes no audit entry.
func (h *LookupSuppressionHandler) Execute(ctx context.Context, q LookupSuppression) (domain.Suppression, error) {
	if errs := domain.CheckAddress("/address", q.Address); len(errs) > 0 {
		return domain.Suppression{}, apperrors.NewBadRequest(CodeInvalidRequest, "The request is not valid.")
	}
	s, err := h.repo.FindByAddress(ctx, domain.AddressKey(q.Address))
	switch {
	case errors.Is(err, suppressions.ErrNotFound):
		return domain.Suppression{}, apperrors.NewNotFound(CodeSuppressionNotFound, "The suppression does not exist.")
	case err != nil:
		return domain.Suppression{}, mapStoreError(err)
	}
	return s, nil
}
