package httpapi

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/techorionai/constellation-email/internal/app/commands"
	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/handlers/http/gen"
)

// The message operations return 501 not_implemented in this version. The next
// issue (techorionai/constellation-email#2) implements them and deletes the 501
// response, which is not in the contract. A release does not come between the
// two issues.
func notImplemented() error {
	return apperrors.NewProblem(http.StatusNotImplemented, CodeNotImplemented, "This operation is not implemented.")
}

// MessagesSend implements gen.StrictServerInterface. It checks that the body
// matches one branch of the send request, and then returns 501.
func (s *Server) MessagesSend(ctx context.Context, req gen.MessagesSendRequestObject) (gen.MessagesSendResponseObject, error) {
	if req.Body == nil || !matchesBranch(req.Body) {
		if p, err := principal(ctx); err == nil && s.d.AuditInvalid != nil {
			s.d.AuditInvalid(ctx, p, commands.ActionMessageSend, "", "", CodeInvalidRequest)
		}
		return nil, apperrors.NewBadRequest(CodeInvalidRequest, "The request is not valid.")
	}
	return nil, notImplemented()
}

// MessagesGet implements gen.StrictServerInterface.
func (s *Server) MessagesGet(context.Context, gen.MessagesGetRequestObject) (gen.MessagesGetResponseObject, error) {
	return nil, notImplemented()
}

// MessagesList implements gen.StrictServerInterface.
func (s *Server) MessagesList(context.Context, gen.MessagesListRequestObject) (gen.MessagesListResponseObject, error) {
	return nil, notImplemented()
}

// matchesBranch tells whether the body matches the template branch or the
// content branch of the send request: it has the sender, at least one
// recipient, and exactly one of the template and the content.
func matchesBranch(b *gen.SendMessageRequest) bool {
	raw, err := b.MarshalJSON()
	if err != nil {
		return false
	}
	var probe struct {
		Template json.RawMessage `json:"template"`
		Content  json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return false
	}
	hasTemplate, hasContent := present(probe.Template), present(probe.Content)
	switch {
	case hasTemplate && !hasContent:
		t, err := b.AsTemplateSendRequest()
		return err == nil && t.From != "" && len(t.To) > 0 && t.Template.Key != "" && t.Template.Variables != nil
	case hasContent && !hasTemplate:
		c, err := b.AsContentSendRequest()
		return err == nil && c.From != "" && len(c.To) > 0 && c.Content.Subject != "" && c.Content.Text != ""
	}
	return false
}

func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}
