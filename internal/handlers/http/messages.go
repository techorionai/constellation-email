package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"regexp"
	"time"

	"github.com/techorionai/constellation-email/internal/app/commands"
	"github.com/techorionai/constellation-email/internal/app/queries"
	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/handlers/apimap"
	"github.com/techorionai/constellation-email/internal/handlers/http/gen"
)

// Limits of the send request that the schema of the contract gives. A body that
// breaks them gives 400. The total of the 3 recipient lists is a rule of the
// command, and it gives 422.
const (
	maxRecipientList  = 50
	maxIdempotencyKey = 255
)

var idempotencyKeyPattern = regexp.MustCompile(`^[ -~]+$`)

// invalidSend writes the invalid audit entry of a send that the server cannot
// read, and returns the 400 error.
func (s *Server) invalidSend(ctx context.Context) error {
	if p, err := principal(ctx); err == nil && s.d.AuditInvalid != nil {
		s.d.AuditInvalid(ctx, p, commands.ActionMessageSend, "", "", CodeInvalidRequest)
	}
	return apperrors.NewBadRequest(CodeInvalidRequest, "The request is not valid.")
}

// MessagesSend implements gen.StrictServerInterface.
func (s *Server) MessagesSend(ctx context.Context, req gen.MessagesSendRequestObject) (gen.MessagesSendResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	key := ""
	if req.Params.IdempotencyKey != nil {
		key = *req.Params.IdempotencyKey
		if len(key) < 1 || len(key) > maxIdempotencyKey || !idempotencyKeyPattern.MatchString(key) {
			return nil, s.invalidSend(ctx)
		}
	}
	if req.Body == nil {
		return nil, s.invalidSend(ctx)
	}
	input, sendAt, ok := readSendRequest(req.Body)
	if !ok {
		return nil, s.invalidSend(ctx)
	}
	hash, err := requestHash(req.Body)
	if err != nil {
		return nil, s.invalidSend(ctx)
	}
	m, err := s.d.SendMessage.Execute(ctx, commands.SendMessage{
		Input: input, SendAt: sendAt, IdempotencyKey: key, RequestHash: hash, Principal: p,
	})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Message(m)
	if err != nil {
		return nil, err
	}
	return gen.MessagesSend202JSONResponse{
		Body:    body,
		Headers: gen.MessagesSend202ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// MessagesGet implements gen.StrictServerInterface.
func (s *Server) MessagesGet(ctx context.Context, req gen.MessagesGetRequestObject) (gen.MessagesGetResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	m, err := s.d.GetMessage.Execute(ctx, queries.GetMessage{ID: req.Id.String(), Principal: p})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Message(m)
	if err != nil {
		return nil, err
	}
	return gen.MessagesGet200JSONResponse{
		Body:    body,
		Headers: gen.MessagesGet200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// MessagesList implements gen.StrictServerInterface.
func (s *Server) MessagesList(ctx context.Context, req gen.MessagesListRequestObject) (gen.MessagesListResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	q := queries.ListMessages{Principal: p, CreatedFrom: req.Params.CreatedFrom, CreatedTo: req.Params.CreatedTo}
	if req.Params.Status != nil {
		q.Status = string(*req.Params.Status)
	}
	if req.Params.PageSize != nil {
		size := int(*req.Params.PageSize)
		q.PageSize = &size
	}
	if req.Params.PageToken != nil {
		q.PageToken = *req.Params.PageToken
	}
	res, err := s.d.ListMessages.Execute(ctx, q)
	if err != nil {
		return nil, err
	}
	items := make([]gen.Message, 0, len(res.Items))
	for _, m := range res.Items {
		item, err := apimap.Message(m)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	page := gen.MessagePage{Items: items}
	if res.NextPageToken != "" {
		next := res.NextPageToken
		page.NextPageToken = &next
	}
	return gen.MessagesList200JSONResponse{
		Body:    page,
		Headers: gen.MessagesList200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// requestHash returns the SHA-256 of the canonical form of the body: the JSON
// value with sorted keys and no white space. Two bodies with the same data give
// the same hash.
func requestHash(b *gen.SendMessageRequest) ([]byte, error) {
	raw, err := b.MarshalJSON()
	if err != nil {
		return nil, err
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(canonical)
	return sum[:], nil
}

// readSendRequest maps the body of the contract to the input of the command. It
// returns false if the body does not match one branch of the contract, or if a
// list is longer than its schema limit.
func readSendRequest(b *gen.SendMessageRequest) (domain.NewMessageInput, *time.Time, bool) {
	raw, err := b.MarshalJSON()
	if err != nil {
		return domain.NewMessageInput{}, nil, false
	}
	var probe struct {
		Template json.RawMessage `json:"template"`
		Content  json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return domain.NewMessageInput{}, nil, false
	}
	hasTemplate, hasContent := present(probe.Template), present(probe.Content)
	var (
		in     domain.NewMessageInput
		sendAt *time.Time
		common struct {
			from      string
			fromName  *string
			replyTo   *string
			to        []string
			cc, bcc   *[]string
			threading *gen.MessageThreading
		}
	)
	switch {
	case hasTemplate && !hasContent:
		t, err := b.AsTemplateSendRequest()
		if err != nil || t.Template.Key == "" || t.Template.Variables == nil {
			return in, nil, false
		}
		common.from, common.fromName, common.replyTo, common.to = t.From, t.FromName, t.ReplyTo, t.To
		common.cc, common.bcc, common.threading, sendAt = t.Cc, t.Bcc, t.Threading, t.SendAt
		in.Template = &domain.TemplateRef{Key: t.Template.Key, Variables: t.Template.Variables}
	case hasContent && !hasTemplate:
		c, err := b.AsContentSendRequest()
		if err != nil || c.Content.Subject == "" || c.Content.Text == "" {
			return in, nil, false
		}
		common.from, common.fromName, common.replyTo, common.to = c.From, c.FromName, c.ReplyTo, c.To
		common.cc, common.bcc, common.threading, sendAt = c.Cc, c.Bcc, c.Threading, c.SendAt
		in.Content = &domain.ContentInput{Subject: c.Content.Subject, Text: c.Content.Text, HTML: c.Content.Html}
	default:
		return in, nil, false
	}
	if common.from == "" || len(common.to) == 0 || len(common.to) > maxRecipientList {
		return in, nil, false
	}
	in.From, in.To = common.from, common.to
	if common.fromName != nil {
		in.FromName = *common.fromName
	}
	if common.replyTo != nil {
		in.ReplyTo = *common.replyTo
	}
	for _, list := range []struct {
		src *[]string
		dst *[]string
	}{{common.cc, &in.Cc}, {common.bcc, &in.Bcc}} {
		if list.src == nil {
			continue
		}
		if len(*list.src) > maxRecipientList {
			return in, nil, false
		}
		*list.dst = *list.src
	}
	if th := common.threading; th != nil {
		if th.InReplyTo != nil {
			in.InReplyTo = *th.InReplyTo
		}
		if th.References != nil {
			in.References = *th.References
		}
	}
	return in, sendAt, true
}

func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}
