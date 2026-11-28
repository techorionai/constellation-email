package queries

import (
	"context"
	"errors"
	"time"

	"github.com/techorionai/constellation-platform-go/auth"

	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/messages"
)

// Codes and scopes of the message queries.
const (
	CodeMessageNotFound = "message_not_found"
	// ScopeReadAll lets a principal read the messages of each app.
	ScopeReadAll = "email:message:read_all"
)

// visibleApp gives the app filter of the read rule (decision D23). A principal
// with email:message:read_all sees each app, so the filter is empty and all is
// true. A principal with email:message:read only sees the messages of its app
// claim. A principal with no app claim sees no message, so ok is false.
func visibleApp(p auth.Principal) (app string, all, ok bool) {
	if p.HasScopes(ScopeReadAll) {
		return "", true, true
	}
	return p.App, false, p.App != ""
}

// GetMessage reads one message.
type GetMessage struct {
	// ID is the ID of the message, in lower case text form.
	ID        string
	Principal auth.Principal
}

// GetMessageHandler runs GetMessage.
type GetMessageHandler struct{ store messages.Store }

// NewGetMessage makes the handler.
func NewGetMessage(store messages.Store) *GetMessageHandler { return &GetMessageHandler{store: store} }

// Execute returns the message, or a 404 error. A message of another app gives
// the same 404 error as a message that does not exist.
func (h *GetMessageHandler) Execute(ctx context.Context, q GetMessage) (domain.Message, error) {
	notFound := apperrors.NewNotFound(CodeMessageNotFound, "The message does not exist.")
	app, all, ok := visibleApp(q.Principal)
	if !ok {
		return domain.Message{}, notFound
	}
	m, err := h.store.Get(ctx, domain.MessageID(q.ID))
	switch {
	case errors.Is(err, messages.ErrNotFound):
		return domain.Message{}, notFound
	case err != nil:
		return domain.Message{}, mapStoreError(err)
	case !all && m.SenderApp != app:
		return domain.Message{}, notFound
	}
	return m, nil
}

// ListMessages reads a page of messages, newest first.
type ListMessages struct {
	// Status limits the list to one status. It is empty for all.
	Status string
	// CreatedFrom is the first creation time, included. CreatedTo is the last
	// creation time, not included. A nil value means no limit.
	CreatedFrom *time.Time
	CreatedTo   *time.Time
	// PageSize is nil for the default size.
	PageSize *int
	// PageToken is the token of the previous page, or empty.
	PageToken string
	Principal auth.Principal
}

// ListMessagesResult is a page of messages.
type ListMessagesResult struct {
	Items         []domain.Message
	NextPageToken string
}

// ListMessagesHandler runs ListMessages.
type ListMessagesHandler struct{ store messages.Store }

// NewListMessages makes the handler.
func NewListMessages(store messages.Store) *ListMessagesHandler {
	return &ListMessagesHandler{store: store}
}

func timeText(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// Execute returns a page. A status that is not valid gives a 400 error with the
// code invalid_parameter. A token with other filters gives a 400 error with the
// code invalid_page_token. A principal that sees no message gets an empty page.
func (h *ListMessagesHandler) Execute(ctx context.Context, q ListMessages) (ListMessagesResult, error) {
	size, err := pageSize(q.PageSize)
	if err != nil {
		return ListMessagesResult{}, err
	}
	if q.Status != "" && !validMessageState(domain.MessageState(q.Status)) {
		return ListMessagesResult{}, apperrors.NewBadRequest(CodeInvalidParameter, "The status is not valid.")
	}
	app, _, ok := visibleApp(q.Principal)
	f := filters{App: app, Status: q.Status, From: timeText(q.CreatedFrom), To: timeText(q.CreatedTo)}
	pos, err := after(OpMessagesList, f, q.PageToken)
	if err != nil {
		return ListMessagesResult{}, err
	}
	if !ok {
		return ListMessagesResult{Items: []domain.Message{}}, nil
	}
	var cursor *messages.Cursor
	if pos != nil {
		cursor = &messages.Cursor{CreatedAt: pos.CreatedAt, ID: domain.MessageID(pos.ID)}
	}
	items, err := h.store.List(ctx, messages.Filter{
		App: app, State: domain.MessageState(q.Status), CreatedFrom: q.CreatedFrom, CreatedTo: q.CreatedTo,
	}, cursor, size+1)
	if err != nil {
		return ListMessagesResult{}, mapStoreError(err)
	}
	res := ListMessagesResult{Items: items}
	if len(items) > size {
		res.Items = items[:size]
		last := res.Items[size-1]
		res.NextPageToken = encodePageToken(OpMessagesList, f, position{CreatedAt: last.CreatedAt, ID: string(last.ID)})
	}
	return res, nil
}

func validMessageState(s domain.MessageState) bool {
	switch s {
	case domain.StateQueued, domain.StateSending, domain.StateSent, domain.StatePartiallySent, domain.StateFailed, domain.StateSuppressed:
		return true
	}
	return false
}
