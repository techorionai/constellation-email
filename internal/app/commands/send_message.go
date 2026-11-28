package commands

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/outbox"
	"github.com/techorionai/constellation-platform-go/transaction"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/techorionai/constellation-email/internal/app/sendercheck"
	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/idempotency"
	"github.com/techorionai/constellation-email/internal/ports/messages"
	"github.com/techorionai/constellation-email/internal/ports/senderrules"
	"github.com/techorionai/constellation-email/internal/ports/sendqueue"
	"github.com/techorionai/constellation-email/internal/ports/suppressions"
	"github.com/techorionai/constellation-email/internal/ports/templates"
)

// Codes of the Problem of a refused send.
const (
	CodeSenderNotAllowed      = "sender_not_allowed"
	CodeIdempotencyKeyReused  = "idempotency_key_reused"
	CodeIdempotencyInProgress = "idempotency_request_in_progress"
	// CodeContentTooLarge is the code of the 413 Problem of a message that is
	// larger than the limit of the provider after the encoding.
	CodeContentTooLarge = "content_too_large"
)

// TargetMessage is the target type of the audit entry of a send.
const TargetMessage = "message"

// IdempotencyRetryAfter is the value of Retry-After of a request in progress.
const IdempotencyRetryAfter = time.Second

// SendMessageDeps are the dependencies of the send command.
type SendMessageDeps struct {
	Base
	Messages     messages.Store
	Idempotency  idempotency.Store
	Templates    templates.Repository
	Rules        senderrules.Repository
	Suppressions suppressions.Repository
	Queue        sendqueue.Queue
	// MaxMessageBytes is the largest size of a built message that the provider
	// accepts (Capabilities.MaxMessageBytes of the sender port). The command
	// refuses a larger message with 413, so that the service does not accept a
	// message that the worker cannot send.
	MaxMessageBytes int
	// Events writes the event of a message that no provider call follows.
	Events outbox.Writer
	// NotifyEvents tells the event relay about a new row. It runs after the
	// commit. It can be nil.
	NotifyEvents func()
}

func (d *SendMessageDeps) check() error {
	if d.Messages == nil || d.Idempotency == nil || d.Templates == nil || d.Rules == nil || d.Suppressions == nil ||
		d.Queue == nil || d.Events == nil {
		return errors.New("make the send command: the stores, the queue, and the event writer are required")
	}
	if d.MaxMessageBytes <= 0 {
		return errors.New("make the send command: the message size limit of the provider is required")
	}
	if d.NotifyEvents == nil {
		d.NotifyEvents = func() {}
	}
	return d.Base.check()
}

// SendMessage is the command that accepts a message for a send.
type SendMessage struct {
	Input domain.NewMessageInput
	// SendAt is the send time. A nil value or a time in the past means now.
	SendAt *time.Time
	// IdempotencyKey is the key of the header, or empty.
	IdempotencyKey string
	// RequestHash is the hash of the canonical request body. It is used with the
	// key.
	RequestHash []byte
	// Principal is the caller.
	Principal auth.Principal
}

// SendMessageHandler runs SendMessage.
type SendMessageHandler struct {
	d        SendMessageDeps
	accepted metric.Int64Counter
}

// NewSendMessage makes the handler.
func NewSendMessage(d SendMessageDeps) (*SendMessageHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	accepted, err := otel.Meter("email").Int64Counter("constellation.email.messages.accepted",
		metric.WithUnit("{message}"),
		metric.WithDescription("Messages that the service accepted for a send."))
	if err != nil {
		return nil, fmt.Errorf("make the message counter: %w", err)
	}
	return &SendMessageHandler{d: d, accepted: accepted}, nil
}

func (h *SendMessageHandler) refuse(ctx context.Context, p auth.Principal, code string) {
	h.d.refuse(ctx, p, ActionMessageSend, "", "", code, "Message send refused")
}

func (h *SendMessageHandler) failure(ctx context.Context, err error) error {
	unavailable := errors.Is(err, messages.ErrUnavailable) || errors.Is(err, idempotency.ErrUnavailable) ||
		errors.Is(err, suppressions.ErrUnavailable) || errors.Is(err, senderrules.ErrUnavailable) ||
		errors.Is(err, templates.ErrUnavailable) || h.d.Messages.Unavailable(err)
	return h.d.failure(ctx, "message", err, unavailable)
}

// replay returns the first message of a request that has the same idempotency
// key. The first step of Execute calls it, so that a retry of an accepted
// request gets the first result also if the rules, the templates, or the
// suppressions changed since then. The second result is false if the key is new.
func (h *SendMessageHandler) replay(ctx context.Context, cmd SendMessage) (domain.Message, bool, error) {
	p := cmd.Principal
	if cmd.IdempotencyKey == "" || p.App == "" {
		return domain.Message{}, false, nil
	}
	res, first, err := h.d.Idempotency.Lookup(ctx, idempotency.Key{App: p.App, Key: cmd.IdempotencyKey}, cmd.RequestHash)
	switch {
	case err != nil:
		return domain.Message{}, false, h.failure(ctx, err)
	case res == idempotency.OtherRequest:
		h.refuse(ctx, p, CodeIdempotencyKeyReused)
		return domain.Message{}, false, apperrors.NewProblem(http.StatusUnprocessableEntity, CodeIdempotencyKeyReused, "The idempotency key was used with another request.")
	case res != idempotency.SameRequest:
		return domain.Message{}, false, nil
	}
	m, err := h.d.Messages.Get(ctx, first)
	if err != nil {
		return domain.Message{}, false, h.failure(ctx, err)
	}
	return m, true, nil
}

// Execute checks the idempotency key, checks the request, applies the sender
// rules, renders the template, marks the suppressed recipients, and stores the
// message with its audit entry in one transaction. After the commit it puts the
// message in the queue (decision D15).
func (h *SendMessageHandler) Execute(ctx context.Context, cmd SendMessage) (domain.Message, error) {
	p := cmd.Principal
	now := timestamp(h.d.Now)
	if first, ok, err := h.replay(ctx, cmd); err != nil || ok {
		return first, err
	}
	if v := cmd.Input.Validate(); v != nil {
		h.refuse(ctx, p, v.Code)
		return domain.Message{}, violation(v)
	}
	sendAt := now
	if cmd.SendAt != nil {
		if v := domain.CheckSendAt(*cmd.SendAt, now); v != nil {
			h.refuse(ctx, p, v.Code)
			return domain.Message{}, violation(v)
		}
		if cmd.SendAt.After(now) {
			sendAt = cmd.SendAt.UTC().Truncate(time.Microsecond)
		}
	}
	if err := h.checkSender(ctx, p, cmd.Input.From); err != nil {
		return domain.Message{}, err
	}
	content, templateKey, err := h.content(ctx, p, cmd.Input)
	if err != nil {
		return domain.Message{}, err
	}
	id, err := h.d.NewID()
	if err != nil {
		return domain.Message{}, fmt.Errorf("make the message ID: %w", err)
	}
	m := newMessage(domain.MessageID(id), p.App, cmd.Input, content, templateKey, sendAt, now)
	if err := h.checkBuild(ctx, p, m, now); err != nil {
		return domain.Message{}, err
	}
	suppressedSet, err := h.suppressedSet(ctx, m)
	if err != nil {
		return domain.Message{}, err
	}
	outcome := m.Suppress(suppressedSet, domain.SendEnv{Now: now})
	m = outcome.Message
	suppressed := countState(m, domain.RecipientSuppressed)

	var (
		replay  domain.MessageID
		refused string
	)
	err = h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if cmd.IdempotencyKey != "" {
			res, first, err := h.d.Idempotency.Insert(ctx, idempotency.Key{App: p.App, Key: cmd.IdempotencyKey}, cmd.RequestHash, m.ID)
			if err != nil {
				return err
			}
			switch res {
			case idempotency.SameRequest:
				replay = first
				return nil
			case idempotency.OtherRequest:
				refused = CodeIdempotencyKeyReused
				return errRefused
			case idempotency.InProgress:
				refused = CodeIdempotencyInProgress
				return errRefused
			}
		}
		if err := h.d.Messages.Insert(ctx, m); err != nil {
			return err
		}
		details := map[string]any{"messageId": string(m.ID), "recipientCount": len(m.Recipients), "suppressedCount": suppressed}
		if templateKey != "" {
			details["templateKey"] = templateKey
		}
		if err := h.d.writeAudit(ctx, audit.Entry{
			Action: ActionMessageSend, Target: &audit.Target{Type: TargetMessage, ID: string(m.ID)},
			Summary: "Message accepted for a send", Details: details, Time: now,
		}); err != nil {
			return err
		}
		if len(outcome.Events) > 0 {
			events := make([]outbox.Event, 0, len(outcome.Events))
			for _, e := range outcome.Events {
				events = append(events, outbox.Event{Type: e.Type, Subject: e.Subject(), Data: e.Data(), Actor: outbox.ActorFromPrincipal(p)})
			}
			if err := h.d.Events.Write(ctx, events...); err != nil {
				return &writeError{what: "event", err: err}
			}
			h.d.Tx.AfterCommit(ctx, func(context.Context) { h.d.NotifyEvents() })
		}
		return nil
	}, transaction.Name("send_message"))
	switch {
	case errors.Is(err, errRefused):
		h.refuse(ctx, p, refused)
		if refused == CodeIdempotencyInProgress {
			pe := apperrors.NewConflict(refused, "A request with this idempotency key is in progress.")
			pe.RetryAfter = IdempotencyRetryAfter
			return domain.Message{}, pe
		}
		return domain.Message{}, apperrors.NewProblem(http.StatusUnprocessableEntity, refused, "The idempotency key was used with another request.")
	case err != nil:
		return domain.Message{}, h.failure(ctx, err)
	}
	if replay != "" {
		first, err := h.d.Messages.Get(ctx, replay)
		if err != nil {
			return domain.Message{}, h.failure(ctx, err)
		}
		return first, nil
	}
	if m.State == domain.StateQueued {
		// A failed enqueue does not fail the request. The message is in the
		// store, and the reconcile job puts it in the queue.
		if err := h.d.Queue.Enqueue(context.WithoutCancel(ctx), m.ID, m.NextAttemptAt); err != nil {
			h.d.Log.ErrorContext(ctx, "the message is not in the queue, the reconcile job will add it", "error_type", fmt.Sprintf("%T", err))
		}
	}
	h.accepted.Add(context.WithoutCancel(ctx), 1)
	return m, nil
}

var errRefused = errors.New("the request is refused")

// checkBuild builds the message as a dry run. A message that BuildMessage refuses
// (for example a header line of more than 998 octets) gives 422. A message that
// is larger than the limit of the provider gives 413. The worker builds the same
// message later, so it never fails for these reasons.
func (h *SendMessageHandler) checkBuild(ctx context.Context, p auth.Principal, m domain.Message, now time.Time) error {
	raw, err := domain.BuildMessage(m, now)
	if err != nil {
		v := domain.BuildViolation(err)
		if v == nil {
			return fmt.Errorf("build the message: %w", err)
		}
		h.refuse(ctx, p, v.Code)
		return violation(v)
	}
	if len(raw) > h.d.MaxMessageBytes {
		h.refuse(ctx, p, CodeContentTooLarge)
		return apperrors.NewProblem(http.StatusRequestEntityTooLarge, CodeContentTooLarge, "The message is larger than the provider accepts.")
	}
	return nil
}

// checkSender checks the app claim of the principal and the sender rules of the
// app. One error covers both cases, so that a caller cannot find out which rule
// failed.
func (h *SendMessageHandler) checkSender(ctx context.Context, p auth.Principal, from string) error {
	notAllowed := func() error {
		h.refuse(ctx, p, CodeSenderNotAllowed)
		return apperrors.NewProblem(http.StatusUnprocessableEntity, CodeSenderNotAllowed, "The sender is not allowed for this app.")
	}
	allowed, err := sendercheck.Allowed(ctx, h.d.Rules, p.App, from)
	switch {
	case err != nil:
		return h.failure(ctx, err)
	case !allowed:
		return notAllowed()
	}
	return nil
}

type renderedContent struct {
	subject, text string
	html          *string
}

// content gives the subject and the bodies of the message. A template send
// renders the template (decision D15, step 3).
func (h *SendMessageHandler) content(ctx context.Context, p auth.Principal, in domain.NewMessageInput) (renderedContent, string, error) {
	if in.Template == nil {
		return renderedContent{subject: in.Content.Subject, text: in.Content.Text, html: in.Content.HTML}, "", nil
	}
	t, err := h.d.Templates.GetByKey(ctx, in.Template.Key)
	switch {
	case errors.Is(err, templates.ErrNotFound):
		h.refuse(ctx, p, CodeTemplateNotFound)
		return renderedContent{}, "", apperrors.NewProblem(http.StatusUnprocessableEntity, CodeTemplateNotFound, "The template does not exist.")
	case err != nil:
		return renderedContent{}, "", h.failure(ctx, err)
	}
	r, v := domain.RenderTemplate(t, in.Template.Variables)
	if v != nil {
		h.refuse(ctx, p, v.Code)
		return renderedContent{}, "", violation(v)
	}
	return renderedContent{subject: r.Subject, text: r.Text, html: r.HTML}, t.Key, nil
}

func newMessage(id domain.MessageID, app string, in domain.NewMessageInput, c renderedContent, templateKey string, sendAt, now time.Time) domain.Message {
	m := domain.Message{
		ID: id, SenderApp: app, State: domain.StateQueued, From: domain.Address(in.From), FromName: in.FromName,
		ReplyTo: domain.Address(in.ReplyTo), Subject: c.subject, Text: c.text, HTML: c.html, TemplateKey: templateKey,
		InReplyTo: in.InReplyTo, References: in.References, SendAt: sendAt, NextAttemptAt: sendAt, CreatedAt: now, UpdatedAt: now,
	}
	for _, g := range []struct {
		kind  domain.RecipientKind
		items []string
	}{{domain.KindTo, in.To}, {domain.KindCc, in.Cc}, {domain.KindBcc, in.Bcc}} {
		for _, a := range g.items {
			m.Recipients = append(m.Recipients, domain.Recipient{Address: domain.Address(a), Kind: g.kind, State: domain.RecipientPending})
		}
	}
	return m
}

// suppressedSet looks up the address of each recipient in the suppression list.
func (h *SendMessageHandler) suppressedSet(ctx context.Context, m domain.Message) (map[string]bool, error) {
	set := make(map[string]bool)
	for _, r := range m.Recipients {
		key := domain.AddressKey(string(r.Address))
		if _, done := set[key]; done {
			continue
		}
		_, err := h.d.Suppressions.FindByAddress(ctx, key)
		switch {
		case err == nil:
			set[key] = true
		case errors.Is(err, suppressions.ErrNotFound):
			set[key] = false
		default:
			return nil, h.failure(ctx, err)
		}
	}
	return set, nil
}

func countState(m domain.Message, s domain.RecipientState) int {
	n := 0
	for _, r := range m.Recipients {
		if r.State == s {
			n++
		}
	}
	return n
}
