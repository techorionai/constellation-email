// Package inbound is the processor of the inbound messages. It takes a pending
// row, reads the content through the content port if the provider stored it,
// parses the message, stores the parts, and writes the event
// email.inbound.received (decision D9). It knows only the ports and the domain,
// so a new provider does not change it.
//
// The processor uses 2 short transactions for each row and no transaction
// during the read. The claim sets a lease on the row. The store step checks the
// attempts of the claim, so a late instance cannot overwrite a result.
package inbound

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/techorionai/constellation-platform-go/outbox"
	"github.com/techorionai/constellation-platform-go/transaction"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/charsets"
	portinbound "github.com/techorionai/constellation-email/internal/ports/inbound"
	"github.com/techorionai/constellation-email/internal/ports/inboundcontent"
)

// Defaults of the config.
const (
	DefaultConcurrency    = 1
	DefaultPollInterval   = 5 * time.Second
	DefaultMaxAttempts    = 10
	DefaultMaxAge         = 24 * time.Hour
	DefaultProcessTimeout = 5 * time.Minute
	DefaultMaxBytes       = 40 << 20
	// leaseMargin is added to the process timeout to make the lease of a claim.
	leaseMargin = time.Minute
	// resultTimeout is the time limit of the write of a result. The write goes on
	// after the stop of the processor, so that a parsed message keeps its result.
	resultTimeout = 30 * time.Second
)

// Deps are the dependencies of the processor.
type Deps struct {
	Store portinbound.Store
	// Content reads a stored message. It is nil for a provider with no stored
	// form. A row with a reference then fails with content_refused.
	Content inboundcontent.Fetcher
	// Charsets decodes the character sets of a message. It can be nil.
	Charsets charsets.Decoder
	Tx       transaction.Transactor
	// Events writes the event in the transaction of the result.
	Events outbox.Writer
	// NotifyEvents tells the event relay about a new row. It runs after the
	// commit. A nil value does nothing.
	NotifyEvents func()
	// ClientID is the client ID of the service. It is the actor of the event.
	ClientID string
	// Policy gives the backoff of a retry.
	Policy domain.RetryPolicy

	Concurrency    int
	PollInterval   time.Duration
	MaxAttempts    int
	MaxAge         time.Duration
	ProcessTimeout time.Duration
	MaxBytes       int64
	Limits         domain.InboundLimits

	Log  *slog.Logger
	Now  func() time.Time
	Rand func() float64
}

// Processor processes the pending inbound messages.
type Processor struct {
	d       Deps
	results metric.Int64Counter
	wake    chan struct{}
}

// New checks the dependencies and makes the processor.
func New(d Deps) (*Processor, error) {
	if d.Store == nil || d.Tx == nil || d.Events == nil {
		return nil, errors.New("make the inbound processor: the store, the transactor, and the event writer are required")
	}
	if d.Concurrency == 0 {
		d.Concurrency = DefaultConcurrency
	}
	if d.PollInterval == 0 {
		d.PollInterval = DefaultPollInterval
	}
	if d.MaxAttempts == 0 {
		d.MaxAttempts = DefaultMaxAttempts
	}
	if d.MaxAge == 0 {
		d.MaxAge = DefaultMaxAge
	}
	if d.ProcessTimeout == 0 {
		d.ProcessTimeout = DefaultProcessTimeout
	}
	if d.MaxBytes == 0 {
		d.MaxBytes = DefaultMaxBytes
	}
	if d.Limits == (domain.InboundLimits{}) {
		d.Limits = domain.DefaultInboundLimits()
	}
	if d.NotifyEvents == nil {
		d.NotifyEvents = func() {}
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Policy.Base == 0 {
		d.Policy = domain.RetryPolicy{Base: 30 * time.Second, Max: 30 * time.Minute}
	}
	results, err := otel.Meter("email").Int64Counter("constellation.email.inbound_messages",
		metric.WithUnit("{message}"), metric.WithDescription("Results of the processing of inbound messages, by result."))
	if err != nil {
		return nil, fmt.Errorf("make the inbound message counter: %w", err)
	}
	return &Processor{d: d, results: results, wake: make(chan struct{}, 1)}, nil
}

// Wake tells the processor that a new row exists. It does not block.
func (p *Processor) Wake() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Run starts the workers. It returns when ctx ends and all workers have stopped.
func (p *Processor) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for range p.d.Concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.loop(ctx)
		}()
	}
	wg.Wait()
}

func (p *Processor) loop(ctx context.Context) {
	for ctx.Err() == nil {
		did, err := p.ProcessOne(ctx)
		switch {
		case err != nil:
			if ctx.Err() == nil {
				p.d.Log.ErrorContext(ctx, "the inbound processor cannot claim a message", "error_type", fmt.Sprintf("%T", err))
			}
			p.wait(ctx)
		case !did:
			p.wait(ctx)
		}
	}
}

func (p *Processor) wait(ctx context.Context) {
	t := time.NewTimer(p.d.PollInterval)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-p.wake:
	case <-t.C:
	}
}

func (p *Processor) count(ctx context.Context, result string) {
	p.results.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(attribute.String("result", result)))
}

func (p *Processor) now() time.Time { return p.d.Now().UTC().Truncate(time.Microsecond) }

// ProcessOne takes one due row and processes it. It returns false if no row is
// due. A failure of the row does not give an error: the row gets a state.
func (p *Processor) ProcessOne(ctx context.Context) (bool, error) {
	now := p.now()
	c, err := p.d.Store.Claim(ctx, now, p.d.ProcessTimeout+leaseMargin, p.d.MaxAttempts)
	if errors.Is(err, portinbound.ErrNoWork) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	p.handle(ctx, c)
	return true, nil
}

// fail sets the state failed and writes a log entry and the counter.
func (p *Processor) fail(ctx context.Context, c portinbound.Claim, code string) {
	ctx = p.resultContext(ctx)
	ok, err := p.d.Store.Fail(ctx, c, code, p.now())
	switch {
	case err != nil:
		p.d.Log.ErrorContext(ctx, "the inbound processor cannot set the state failed", "inbound_message_id", c.ID, "code", code)
		p.count(ctx, "error")
	case !ok:
		p.count(ctx, "discarded")
	default:
		p.d.Log.WarnContext(ctx, "an inbound message failed", "inbound_message_id", c.ID, "provider", c.Provider, "code", code)
		p.count(ctx, "failed")
	}
}

// retry is for a read of the content that failed. It moves the next attempt, or
// sets the state failed after the limits.
func (p *Processor) retry(ctx context.Context, c portinbound.Claim, reason string) {
	if c.Attempts >= p.d.MaxAttempts || p.now().Sub(c.ReceivedAt) >= p.d.MaxAge {
		p.fail(ctx, c, domain.InboundFetchFailed)
		return
	}
	p.postpone(ctx, c, reason)
}

// postpone moves the next attempt of the row. It logs and counts a retry only if
// the store moved the attempt. If the store cannot move it, the lease of the claim
// ends and the row comes back. The claim of the store sets the state failed when
// the attempts reach the limit.
func (p *Processor) postpone(ctx context.Context, c portinbound.Claim, reason string) {
	ctx = p.resultContext(ctx)
	at := p.now().Add(p.d.Policy.Backoff(c.Attempts, p.d.Rand))
	moved, err := p.d.Store.Defer(ctx, c, at)
	switch {
	case err != nil:
		p.d.Log.ErrorContext(ctx, "the inbound processor cannot move the next attempt", "inbound_message_id", c.ID)
		p.count(ctx, "error")
	case !moved:
		// Another instance has the row. This result is not used.
		p.count(ctx, "discarded")
	default:
		p.d.Log.WarnContext(ctx, "an inbound message waits for a new attempt", "inbound_message_id", c.ID, "provider", c.Provider,
			"attempt", c.Attempts, "reason", reason)
		p.count(ctx, "retry")
	}
}

func (p *Processor) resultContext(ctx context.Context) context.Context {
	return context.WithoutCancel(ctx)
}

func (p *Processor) handle(ctx context.Context, c portinbound.Claim) {
	if c.Verdicts.Virus == domain.VerdictFail {
		p.fail(ctx, c, domain.InboundVirusDetected)
		return
	}
	raw, ok := p.read(ctx, c)
	if !ok {
		return
	}
	if int64(len(raw)) > p.d.MaxBytes {
		p.fail(ctx, c, domain.InboundTooLarge)
		return
	}
	var cr domain.CharsetReader
	if p.d.Charsets != nil {
		cr = p.d.Charsets.Reader
	}
	msg, err := domain.ParseInbound(raw, p.d.Limits, cr)
	if err != nil {
		p.fail(ctx, c, domain.InboundUnreadable)
		return
	}
	p.store(ctx, c, raw, msg)
}

// read returns the raw message. It returns false if it handled the row.
func (p *Processor) read(ctx context.Context, c portinbound.Claim) ([]byte, bool) {
	if c.Ref == nil {
		if len(c.Raw) == 0 {
			p.fail(ctx, c, domain.InboundUnreadable)
			return nil, false
		}
		return c.Raw, true
	}
	if p.d.Content == nil {
		p.fail(ctx, c, domain.InboundContentRefused)
		return nil, false
	}
	fctx, cancel := context.WithTimeout(ctx, p.d.ProcessTimeout)
	defer cancel()
	raw, err := p.d.Content.Fetch(fctx, *c.Ref, p.d.MaxBytes)
	switch {
	case err == nil:
		return raw, true
	case ctx.Err() != nil:
		// The service stops. The lease ends, and the row comes back.
		return nil, false
	case errors.Is(err, inboundcontent.ErrNotFound):
		p.fail(ctx, c, domain.InboundContentNotFound)
	case errors.Is(err, inboundcontent.ErrTooLarge):
		p.fail(ctx, c, domain.InboundTooLarge)
	case errors.Is(err, inboundcontent.ErrRefused):
		p.fail(ctx, c, domain.InboundContentRefused)
	default:
		reason := inboundcontent.Reason(err)
		if reason == "" {
			reason = "fetch_error"
		}
		p.retry(ctx, c, reason)
	}
	return nil, false
}

// store runs the second transaction: the parsed form and the event.
func (p *Processor) store(ctx context.Context, c portinbound.Claim, raw []byte, msg domain.InboundMessage) {
	rctx, cancel := context.WithTimeout(p.resultContext(ctx), resultTimeout)
	defer cancel()
	stored := false
	err := p.d.Tx.WithinTx(rctx, func(ctx context.Context) error {
		ok, err := p.d.Store.Store(ctx, c, portinbound.Result{Raw: raw, Message: msg}, p.now())
		if err != nil || !ok {
			return err
		}
		stored = true
		ev := domain.InboundEvent{
			ID: c.ID, RecipientCount: len(c.Recipients), SizeBytes: int64(len(raw)), AttachmentCount: len(msg.Attachments),
			HasText: msg.HasText, HasHTML: msg.HasHTML, IsReply: msg.IsReply, AutoSubmitted: msg.AutoSubmitted, Verdicts: c.Verdicts,
		}
		if err := p.d.Events.Write(ctx, outbox.Event{
			Type: domain.EventInboundReceived, Subject: ev.Subject(), Data: ev.Data(), Actor: outbox.ServiceActor(p.d.ClientID),
		}); err != nil {
			return fmt.Errorf("write the event: %w", err)
		}
		p.d.Tx.AfterCommit(ctx, func(context.Context) { p.d.NotifyEvents() })
		return nil
	}, transaction.Name("store_inbound_message"))
	switch {
	case err != nil:
		// A store error is not a fault of the content, so it never sets the state
		// failed here. The next attempt comes after the backoff.
		p.postpone(ctx, c, "store_error")
	case !stored:
		// Another instance has the row. This result is not used.
		p.count(ctx, "discarded")
	default:
		p.count(ctx, "available")
	}
}
