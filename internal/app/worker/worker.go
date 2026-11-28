// Package worker is the send worker. It leases the due messages from the queue,
// sends them with the provider port, and writes the result (decisions D8 to D14).
// It knows only the ports and the domain, so a new provider does not change it.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/techorionai/constellation-platform-go/transaction"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/techorionai/constellation-email/internal/app/sendercheck"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/mailsender"
	"github.com/techorionai/constellation-email/internal/ports/messages"
	"github.com/techorionai/constellation-email/internal/ports/senderrules"
	"github.com/techorionai/constellation-email/internal/ports/sendqueue"
	"github.com/techorionai/constellation-email/internal/ports/suppressions"
)

// Defaults and limits of the config.
const (
	DefaultConcurrency       = 4
	DefaultPollInterval      = time.Second
	DefaultLease             = 2 * time.Minute
	DefaultReconcileInterval = time.Minute
	reconcileBatch           = 500
	// resultTimeout is the time limit of the write of a result. The write goes on
	// after the stop of the worker, so that a send that the provider accepted
	// keeps its result.
	resultTimeout = 30 * time.Second
)

// Deps are the dependencies of the worker.
type Deps struct {
	Messages     messages.Store
	Suppressions suppressions.Repository
	// Rules is the store of the sender rules. The claim checks the rules again,
	// so that a deleted rule stops a message that waits in the queue.
	Rules  senderrules.Repository
	Queue  sendqueue.Queue
	Sender mailsender.Sender
	Tx     transaction.Transactor
	// Provider is the name of the provider for the metrics and the spans.
	Provider string
	Policy   domain.RetryPolicy

	Concurrency       int
	PollInterval      time.Duration
	Lease             time.Duration
	ReconcileInterval time.Duration

	Log *slog.Logger
	Now func() time.Time
	// NewID makes the ID of a suppression. A nil value makes a UUIDv7.
	NewID func() string
	// Rand is the source of the jitter. A nil value uses math/rand/v2.
	Rand func() float64
	// AfterSend is a hook for tests. It runs after the provider call and before
	// the write of the result. If it returns true, the worker stops the message
	// there, as after a crash. Production code leaves it nil.
	AfterSend func(id domain.MessageID) bool
}

// Worker sends the messages of the queue.
type Worker struct {
	d        Deps
	counter  metric.Int64Counter
	duration metric.Float64Histogram
	tracer   trace.Tracer
}

// New checks the dependencies and makes the worker.
func New(d Deps) (*Worker, error) {
	if d.Messages == nil || d.Suppressions == nil || d.Rules == nil || d.Queue == nil || d.Sender == nil || d.Tx == nil || d.Provider == "" {
		return nil, errors.New("make the worker: the stores, the rules, the queue, the sender, the transactor, and the provider name are required")
	}
	if d.Concurrency == 0 {
		d.Concurrency = DefaultConcurrency
	}
	if d.PollInterval == 0 {
		d.PollInterval = DefaultPollInterval
	}
	if d.Lease == 0 {
		d.Lease = DefaultLease
	}
	if d.ReconcileInterval == 0 {
		d.ReconcileInterval = DefaultReconcileInterval
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.NewID == nil {
		d.NewID = func() string {
			id, err := uuid.NewV7()
			if err != nil {
				// The only error is a failed read of the random source.
				panic(err)
			}
			return id.String()
		}
	}
	meter := otel.Meter("email")
	counter, err := meter.Int64Counter("constellation.email.messages",
		metric.WithUnit("{message}"), metric.WithDescription("Results of the send attempts, by provider and result."))
	if err != nil {
		return nil, fmt.Errorf("make the message counter: %w", err)
	}
	duration, err := meter.Float64Histogram("constellation.email.send.duration",
		metric.WithUnit("s"), metric.WithDescription("Duration of one call of the provider."))
	if err != nil {
		return nil, fmt.Errorf("make the send duration histogram: %w", err)
	}
	w := &Worker{d: d, counter: counter, duration: duration, tracer: otel.Tracer("email")}
	if _, err := meter.Int64ObservableGauge("constellation.email.queue.depth",
		metric.WithUnit("{message}"), metric.WithDescription("Number of messages in the send queue."),
		metric.WithInt64Callback(func(ctx context.Context, o metric.Int64Observer) error {
			ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			if n, err := d.Queue.Depth(ctx); err == nil {
				o.Observe(int64(n))
			}
			return nil
		})); err != nil {
		return nil, fmt.Errorf("make the queue depth gauge: %w", err)
	}
	return w, nil
}

func (w *Worker) env(now time.Time) domain.SendEnv {
	return domain.SendEnv{Now: now.UTC().Truncate(time.Microsecond), Policy: w.d.Policy, NewID: w.d.NewID, Rand: w.d.Rand}
}

// Run starts the workers and the reconcile job. It returns when ctx ends and all
// workers have stopped.
func (w *Worker) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for range w.d.Concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.loop(ctx)
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		w.reconcileLoop(ctx)
	}()
	wg.Wait()
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (w *Worker) loop(ctx context.Context) {
	for ctx.Err() == nil {
		ids, err := w.d.Queue.Lease(ctx, w.d.Now(), 1, w.d.Lease)
		if err != nil {
			if ctx.Err() == nil {
				w.d.Log.ErrorContext(ctx, "the worker cannot lease a message", "error_type", errType(err))
			}
			sleep(ctx, w.d.PollInterval)
			continue
		}
		if len(ids) == 0 {
			sleep(ctx, w.d.PollInterval)
			continue
		}
		for _, id := range ids {
			w.Process(ctx, id)
		}
	}
}

func (w *Worker) reconcileLoop(ctx context.Context) {
	for ctx.Err() == nil {
		if err := w.Reconcile(ctx); err != nil && ctx.Err() == nil {
			w.d.Log.ErrorContext(ctx, "the reconcile job failed", "error_type", errType(err))
		}
		sleep(ctx, w.d.ReconcileInterval)
	}
}

// Reconcile puts each message in the state queued or sending in the queue, with
// its due time. A message that is in the queue does not change, also if it has a
// lease. The job puts back the IDs after a restart of Valkey with no data, and
// after a failed enqueue (decision D9).
func (w *Worker) Reconcile(ctx context.Context) error {
	var after domain.MessageID
	for {
		batch, err := w.d.Messages.Pending(ctx, after, reconcileBatch)
		if err != nil {
			return err
		}
		for _, p := range batch {
			if err := w.d.Queue.Enqueue(ctx, p.ID, p.Due); err != nil {
				return err
			}
		}
		if len(batch) < reconcileBatch {
			return nil
		}
		after = batch[len(batch)-1].ID
	}
}

// claim is the result of the first transaction.
type claim struct {
	// msg is the message to send, with the state sending.
	msg domain.Message
	// done is true when no send is needed: the message is final, or it does not
	// exist.
	done bool
	// skip is true when another instance has the message or it is not due.
	skip bool
	// outcome is the outcome that the claim wrote, for the metrics.
	outcome *domain.SendOutcome
}

// Process sends one message that the worker leased. It never returns an error.
// A step that fails leaves the message in the queue. The lease ends and the
// message comes back.
func (w *Worker) Process(ctx context.Context, id domain.MessageID) {
	c, err := w.claim(ctx, id)
	if err != nil {
		if ctx.Err() == nil {
			w.d.Log.ErrorContext(ctx, "the worker cannot claim a message", "error_type", errType(err))
		}
		return
	}
	switch {
	case c.skip:
		return
	case c.done:
		w.record(ctx, c.outcome, nil)
		w.ack(ctx, id)
		return
	}
	outcome, sendErr := w.send(ctx, c.msg)
	if sendErr != nil && ctx.Err() != nil {
		// The worker stops. The message stays in the state sending, and the lease
		// gives it back.
		return
	}
	if w.d.AfterSend != nil && w.d.AfterSend(id) {
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resultTimeout)
	defer cancel()
	if err := w.d.Messages.WriteResult(wctx, outcome); err != nil {
		if errors.Is(err, messages.ErrStale) {
			// The lease ended while the send ran, and another attempt has the
			// message. The other attempt writes the result and removes the ID.
			w.d.Log.WarnContext(wctx, "the result of a send is late, another attempt has the message",
				"message_id", string(id))
			return
		}
		w.d.Log.ErrorContext(wctx, "the worker cannot write the result of a send, the message stays in the queue",
			"error_type", errType(err))
		return
	}
	w.record(wctx, &outcome, sendErr)
	if outcome.Retry {
		if err := w.d.Queue.Retry(wctx, id, outcome.Message.NextAttemptAt); err != nil {
			w.d.Log.ErrorContext(wctx, "the worker cannot set the retry time", "error_type", errType(err))
		}
		return
	}
	w.ack(wctx, id)
}

func (w *Worker) ack(ctx context.Context, id domain.MessageID) {
	if err := w.d.Queue.Ack(context.WithoutCancel(ctx), id); err != nil {
		w.d.Log.ErrorContext(ctx, "the worker cannot remove a message from the queue", "error_type", errType(err))
	}
}

// claim locks the message, applies the suppressions and the expiry, and sets the
// state sending (decision D10).
func (w *Worker) claim(ctx context.Context, id domain.MessageID) (claim, error) {
	var c claim
	err := w.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		c = claim{}
		m, err := w.d.Messages.LockForSend(ctx, id)
		switch {
		case errors.Is(err, messages.ErrNotFound):
			c.done = true
			return nil
		case errors.Is(err, messages.ErrBusy):
			c.skip = true
			return nil
		case err != nil:
			return err
		}
		now := w.d.Now()
		env := w.env(now)
		if m.State != domain.StateQueued && m.State != domain.StateSending {
			c.done = true
			return nil
		}
		if m.State == domain.StateQueued && m.NextAttemptAt.After(now) {
			// The due time in the queue is earlier than the due time of the
			// message. Set the queue to the time of the message.
			c.skip = true
			if err := w.d.Queue.Retry(ctx, id, m.NextAttemptAt); err != nil {
				return err
			}
			return nil
		}
		if m.Expired(w.d.Policy, now) {
			o := m.Expire(env)
			c.done, c.outcome = true, &o
			return w.d.Messages.WriteResult(ctx, o)
		}
		// The sender rules apply at the accept step and again here (decision
		// D15). An admin can stop the queued mail of an app with a rule delete.
		allowed, err := sendercheck.Allowed(ctx, w.d.Rules, m.SenderApp, string(m.From))
		if err != nil {
			return err
		}
		if !allowed {
			w.d.Log.WarnContext(ctx, "the sender rules do not allow the sender of a queued message, the message fails",
				"message_id", string(m.ID), "app", m.SenderApp)
			o := m.ApplyError(&domain.SendError{Kind: domain.FailurePermanent, Reason: domain.ReasonSenderNotAllowed}, env)
			c.done, c.outcome = true, &o
			return w.d.Messages.WriteResult(ctx, o)
		}
		set, err := w.suppressed(ctx, m)
		if err != nil {
			return err
		}
		o := m.Suppress(set, env)
		if len(o.Message.Pending()) == 0 {
			c.done, c.outcome = true, &o
			return w.d.Messages.WriteResult(ctx, o)
		}
		o.Message = o.Message.Begin(env.Now)
		c.msg = o.Message
		return w.d.Messages.WriteResult(ctx, o)
	}, transaction.Name("claim_message"))
	return c, err
}

func (w *Worker) suppressed(ctx context.Context, m domain.Message) (map[string]bool, error) {
	set := make(map[string]bool)
	for _, a := range m.Pending() {
		key := domain.AddressKey(string(a))
		if _, done := set[key]; done {
			continue
		}
		_, err := w.d.Suppressions.FindByAddress(ctx, key)
		switch {
		case err == nil:
			set[key] = true
		case errors.Is(err, suppressions.ErrNotFound):
			set[key] = false
		default:
			return nil, err
		}
	}
	return set, nil
}

// send builds the message, calls the provider, and returns the outcome. The
// second result is the send error of the provider, for the metrics.
func (w *Worker) send(ctx context.Context, m domain.Message) (domain.SendOutcome, *domain.SendError) {
	env := w.env(w.d.Now())
	raw, err := domain.BuildMessage(m, env.Now)
	if err != nil {
		w.d.Log.ErrorContext(ctx, "a stored message cannot be built", "message_id", string(m.ID), "error_type", errType(err))
		se := &domain.SendError{Kind: domain.FailurePermanent, Reason: domain.ReasonMessageRejected}
		return m.ApplyError(se, env), se
	}
	if len(raw) > w.d.Sender.Capabilities().MaxMessageBytes {
		return m.TooLarge(env), &domain.SendError{Kind: domain.FailurePermanent, Reason: domain.ReasonMessageTooLarge}
	}
	out := mailsender.OutboundMessage{MessageID: m.ID, From: m.From, Recipients: m.Pending(), Raw: raw}

	ctx, span := w.tracer.Start(ctx, "email.send", trace.WithAttributes(attribute.String("email.provider", w.d.Provider)))
	start := time.Now()
	res, err := w.d.Sender.Send(ctx, out)
	w.duration.Record(context.WithoutCancel(ctx), time.Since(start).Seconds(),
		metric.WithAttributes(attribute.String("provider", w.d.Provider)))
	defer span.End()
	if err == nil {
		return m.ApplyResult(res, env), nil
	}
	var se *domain.SendError
	if !errors.As(err, &se) {
		if ctx.Err() != nil {
			return domain.SendOutcome{}, &domain.SendError{Kind: domain.FailureTransient, Reason: domain.ReasonTimeout}
		}
		// An adapter must return a *domain.SendError. Treat another error as a
		// temporary failure, and log the type only.
		w.d.Log.ErrorContext(ctx, "the provider returned an error that is not a send error", "error_type", fmt.Sprintf("%T", err))
		se = &domain.SendError{Kind: domain.FailureTransient, Reason: domain.ReasonTemporary}
	}
	span.SetAttributes(attribute.String("email.failure_kind", string(se.Kind)), attribute.String("email.failure_reason", se.Reason))
	span.SetStatus(codes.Error, "send failed")
	if se.Kind == domain.FailureProviderUnavailable {
		w.d.Log.ErrorContext(ctx, "the provider cannot send, check its configuration or account",
			"provider", w.d.Provider, "failure_kind", string(se.Kind), "reason", se.Reason)
	} else {
		w.d.Log.WarnContext(ctx, "the send failed", "provider", w.d.Provider, "failure_kind", string(se.Kind), "reason", se.Reason)
	}
	return m.ApplyError(se, env), se
}

// record counts the result of an attempt.
func (w *Worker) record(ctx context.Context, o *domain.SendOutcome, se *domain.SendError) {
	if o == nil {
		return
	}
	result := string(o.Message.State)
	switch {
	case se != nil && se.Kind == domain.FailureProviderUnavailable:
		result = "provider_error"
	case o.Retry:
		result = "retry"
	}
	w.counter.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(
		attribute.String("provider", w.d.Provider), attribute.String("result", result)))
}

// errType returns the type of the innermost error of err, for the logs. It follows
// each Unwrap, also for an error with more than one wrapped error (the last one
// is the cause), and it never returns the text of an error.
func errType(err error) string {
	for {
		switch u := err.(type) { //nolint:errorlint // The code walks the chain by hand, to find the innermost error.
		case interface{ Unwrap() []error }:
			errs := u.Unwrap()
			if len(errs) == 0 {
				return fmt.Sprintf("%T", err)
			}
			err = errs[len(errs)-1]
		case interface{ Unwrap() error }:
			next := u.Unwrap()
			if next == nil {
				return fmt.Sprintf("%T", err)
			}
			err = next
		default:
			return fmt.Sprintf("%T", err)
		}
	}
}
