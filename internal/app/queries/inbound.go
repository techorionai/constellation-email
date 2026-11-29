package queries

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/transaction"

	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inbound"
)

// Codes and operation names of the inbound message queries.
const (
	CodeInboundMessageNotFound = "inbound_message_not_found"
	CodeAttachmentNotFound     = "attachment_not_found"
	// MaxAttachmentIndex is the largest index of an attachment. The parser reads
	// a maximum of 200 parts.
	MaxAttachmentIndex = 199

	OpInboundGet           = "InboundMessages_get"
	OpInboundGetRaw        = "InboundMessages_getRaw"
	OpInboundGetAttachment = "InboundMessages_getAttachment"
)

// InboundReader is the base of the 4 read queries. A read writes one audit entry
// (decision D19). The query writes the entry after it reads the row and before
// the handler sends the body. If the write fails, the query gives a 503 error
// and no content.
type InboundReader struct {
	Store inbound.Store
	Tx    transaction.Transactor
	Audit audit.Writer
	// NotifyAudit tells the audit relay about a new entry. It runs after the
	// commit. A nil value does nothing.
	NotifyAudit func()
}

func (r InboundReader) check() error {
	if r.Store == nil || r.Tx == nil || r.Audit == nil {
		return errors.New("make the inbound query: the store, the transactor, and the audit writer are required")
	}
	return nil
}

// auditRead writes the read entry. id is empty for a list.
func (r InboundReader) auditRead(ctx context.Context, op, id string, found bool) error {
	result, outcome := audit.Success, "success"
	if !found {
		result, outcome = audit.Invalid, "not_found"
	}
	e := audit.Entry{
		Action: domain.AuditInboundMessageRead, Result: result, Summary: "Inbound message read",
		Details: map[string]any{"operation": op, "result": outcome},
	}
	if id != "" {
		e.Target = &audit.Target{Type: domain.TargetInboundMessage, ID: id}
	} else {
		e.Details["resource"] = domain.TargetInboundMessage
	}
	err := r.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := r.Audit.Write(ctx, e); err != nil {
			return err
		}
		r.Tx.AfterCommit(ctx, func(context.Context) {
			if r.NotifyAudit != nil {
				r.NotifyAudit()
			}
		})
		return nil
	}, transaction.Name("audit_inbound_read"))
	if err != nil {
		return apperrors.NewUnavailable()
	}
	return nil
}

func notFoundInbound() error {
	return apperrors.NewNotFound(CodeInboundMessageNotFound, "The inbound message does not exist.")
}

// readThenAudit writes the audit entry for a read that is complete. A missing
// message gives an entry with the result not_found and a 404 error.
func (r InboundReader) readThenAudit(ctx context.Context, op, id string, err error) error {
	if err != nil {
		return r.readFailed(ctx, op, id, err)
	}
	return r.auditRead(ctx, op, id, true)
}

// readFailed maps the error of a read of the store. A missing message gives an
// entry with the result not_found and a 404 error.
func (r InboundReader) readFailed(ctx context.Context, op, id string, err error) error {
	if errors.Is(err, inbound.ErrNotFound) {
		if aerr := r.auditRead(ctx, op, id, false); aerr != nil {
			return aerr
		}
		return notFoundInbound()
	}
	return mapInboundError(err)
}

// acquire waits for a free slot of the semaphore until the context ends. The
// semaphore limits the raw messages in memory (up to 40 MiB each). A request takes
// a slot before it reads the raw bytes. It returns the function that frees the
// slot, or a 503 error if the context ends.
func acquire(ctx context.Context, slots chan struct{}) (func(), error) {
	select {
	case slots <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-slots }) }, nil
	case <-ctx.Done():
		return nil, apperrors.NewUnavailable()
	}
}

// InboundRawResult is the raw bytes of an inbound message. The caller holds a slot
// of the semaphore until it calls Release. It must call Release after it has
// written the bytes to the client. More than one call is safe.
type InboundRawResult struct {
	Data    []byte
	Release func()
}

func mapInboundError(err error) error {
	if errors.Is(err, inbound.ErrUnavailable) {
		return apperrors.NewUnavailable()
	}
	return err
}

// GetInboundMessage reads one inbound message.
type GetInboundMessage struct {
	// ID is the ID of the inbound message, in lower case text form.
	ID string
}

// GetInboundMessageHandler runs GetInboundMessage.
type GetInboundMessageHandler struct{ r InboundReader }

// NewGetInboundMessage makes the handler.
func NewGetInboundMessage(r InboundReader) (*GetInboundMessageHandler, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	return &GetInboundMessageHandler{r: r}, nil
}

// Execute returns the message with the state available, or a 404 error.
func (h *GetInboundMessageHandler) Execute(ctx context.Context, q GetInboundMessage) (inbound.Message, error) {
	m, err := h.r.Store.Get(ctx, q.ID)
	if err := h.r.readThenAudit(ctx, OpInboundGet, q.ID, err); err != nil {
		return inbound.Message{}, err
	}
	return m, nil
}

// GetInboundRaw reads the raw bytes of one inbound message.
type GetInboundRaw struct{ ID string }

// GetInboundRawHandler runs GetInboundRaw. A semaphore limits the number of raw
// messages that the handler reads at the same time.
type GetInboundRawHandler struct {
	r     InboundReader
	slots chan struct{}
}

// NewGetInboundRaw makes the handler. concurrency is the size of the semaphore.
func NewGetInboundRaw(r InboundReader, concurrency int) (*GetInboundRawHandler, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	if concurrency < 1 {
		return nil, fmt.Errorf("make the raw query: the concurrency must be 1 or more")
	}
	return &GetInboundRawHandler{r: r, slots: make(chan struct{}, concurrency)}, nil
}

// Execute returns the raw bytes, or a 404 error. A request waits for a free slot
// until its context ends, and then it gives a 503 error. The read of the raw bytes
// starts after the request has a slot. On success, the slot stays held until the
// caller calls Release on the result (R19). On an error, the slot is free.
func (h *GetInboundRawHandler) Execute(ctx context.Context, q GetInboundRaw) (InboundRawResult, error) {
	release, err := acquire(ctx, h.slots)
	if err != nil {
		return InboundRawResult{}, err
	}
	raw, err := h.r.Store.Raw(ctx, q.ID)
	if err := h.r.readThenAudit(ctx, OpInboundGetRaw, q.ID, err); err != nil {
		release()
		return InboundRawResult{}, err
	}
	return InboundRawResult{Data: raw, Release: release}, nil
}

// GetInboundAttachment reads the decoded bytes of one attachment.
type GetInboundAttachment struct {
	ID    string
	Index int
}

// InboundAttachmentResult is the decoded attachment and its safe name.
type InboundAttachmentResult struct {
	Data []byte
	// Filename is the safe file name. It is attachment-<index> if the part has
	// no name.
	Filename string
	// Release frees the slot of the semaphore. The caller must call it after it has
	// written the data to the client. More than one call is safe.
	Release func()
}

// GetInboundAttachmentHandler runs GetInboundAttachment. A semaphore limits the
// number of parses at the same time (decision D13).
type GetInboundAttachmentHandler struct {
	r        InboundReader
	limits   domain.InboundLimits
	charsets domain.CharsetReader
	slots    chan struct{}
}

// NewGetInboundAttachment makes the handler. concurrency is the size of the
// semaphore. charsets decodes the character sets of a file name. It must be the
// function that the processor uses, so that the name of the download is the name
// of the parsed message. It can be nil.
func NewGetInboundAttachment(r InboundReader, limits domain.InboundLimits, concurrency int, charsets domain.CharsetReader) (*GetInboundAttachmentHandler, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	if concurrency < 1 {
		return nil, fmt.Errorf("make the attachment query: the concurrency must be 1 or more")
	}
	return &GetInboundAttachmentHandler{r: r, limits: limits, charsets: charsets, slots: make(chan struct{}, concurrency)}, nil
}

// Execute parses the raw message again and returns the attachment. An index
// out of the range 0 to 199 gives a 400 error with the code invalid_parameter. An
// index that the message does not have gives a 404 error with the code
// attachment_not_found. A request waits for a free slot until its context ends.
// Then it gives a 503 error. The read of the raw bytes starts after the request has
// a slot. On success, the slot stays held until the caller calls Release on the
// result (R19). The audit entry comes after the parse. A parse error that is not a
// missing attachment gives an internal error, and the request writes no entry.
func (h *GetInboundAttachmentHandler) Execute(ctx context.Context, q GetInboundAttachment) (InboundAttachmentResult, error) {
	if q.Index < 0 || q.Index > MaxAttachmentIndex {
		return InboundAttachmentResult{}, apperrors.NewBadRequest(CodeInvalidParameter, "The index is not valid.")
	}
	release, err := acquire(ctx, h.slots)
	if err != nil {
		return InboundAttachmentResult{}, err
	}
	ok := false
	defer func() {
		if !ok {
			release()
		}
	}()
	raw, err := h.r.Store.Raw(ctx, q.ID)
	if err != nil {
		return InboundAttachmentResult{}, h.r.readFailed(ctx, OpInboundGetAttachment, q.ID, err)
	}
	data, name, err := domain.InboundAttachment(raw, q.Index, h.limits, h.charsets)
	switch {
	case errors.Is(err, domain.ErrAttachmentNotFound):
		if aerr := h.r.auditRead(ctx, OpInboundGetAttachment, q.ID, false); aerr != nil {
			return InboundAttachmentResult{}, aerr
		}
		return InboundAttachmentResult{}, apperrors.NewNotFound(CodeAttachmentNotFound, "The attachment does not exist.")
	case err != nil:
		return InboundAttachmentResult{}, fmt.Errorf("read the attachment of an inbound message: %w", err)
	}
	if err := h.r.auditRead(ctx, OpInboundGetAttachment, q.ID, true); err != nil {
		return InboundAttachmentResult{}, err
	}
	if name == "" {
		name = fmt.Sprintf("attachment-%d", q.Index)
	}
	ok = true
	return InboundAttachmentResult{Data: data, Filename: name, Release: release}, nil
}

// ListInboundMessages reads a page of inbound messages, newest first.
type ListInboundMessages struct {
	// ReceivedFrom is the first received time, included. ReceivedTo is the last
	// received time, not included. A nil value means no limit.
	ReceivedFrom *time.Time
	ReceivedTo   *time.Time
	PageSize     *int
	PageToken    string
}

// ListInboundMessagesResult is a page of inbound messages.
type ListInboundMessagesResult struct {
	Items         []inbound.Summary
	NextPageToken string
}

// ListInboundMessagesHandler runs ListInboundMessages.
type ListInboundMessagesHandler struct{ r InboundReader }

// NewListInboundMessages makes the handler.
func NewListInboundMessages(r InboundReader) (*ListInboundMessagesHandler, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	return &ListInboundMessagesHandler{r: r}, nil
}

// Execute returns a page. A page size out of range, and a range with a start
// that is not before the end, give a 400 error with the code invalid_parameter.
// A token of another operation or with other filters gives a 400 error with the
// code invalid_page_token. A request with no token writes one audit entry.
func (h *ListInboundMessagesHandler) Execute(ctx context.Context, q ListInboundMessages) (ListInboundMessagesResult, error) {
	size, err := pageSize(q.PageSize)
	if err != nil {
		return ListInboundMessagesResult{}, err
	}
	if q.ReceivedFrom != nil && q.ReceivedTo != nil && !q.ReceivedFrom.Before(*q.ReceivedTo) {
		return ListInboundMessagesResult{}, apperrors.NewBadRequest(CodeInvalidParameter, "The receivedFrom is not before the receivedTo.")
	}
	f := filters{From: timeText(q.ReceivedFrom), To: timeText(q.ReceivedTo)}
	pos, err := after(OpInboundList, f, q.PageToken)
	if err != nil {
		return ListInboundMessagesResult{}, err
	}
	var cursor *inbound.Cursor
	if pos != nil {
		cursor = &inbound.Cursor{ReceivedAt: pos.CreatedAt, ID: pos.ID}
	}
	items, err := h.r.Store.List(ctx, inbound.Filter{From: q.ReceivedFrom, To: q.ReceivedTo}, cursor, size+1)
	if err != nil {
		return ListInboundMessagesResult{}, mapInboundError(err)
	}
	if q.PageToken == "" {
		if err := h.r.auditRead(ctx, OpInboundList, "", true); err != nil {
			return ListInboundMessagesResult{}, err
		}
	}
	res := ListInboundMessagesResult{Items: items}
	if len(items) > size {
		res.Items = items[:size]
		last := res.Items[size-1]
		res.NextPageToken = encodePageToken(OpInboundList, f, position{CreatedAt: last.ReceivedAt, ID: last.ID})
	}
	return res, nil
}
