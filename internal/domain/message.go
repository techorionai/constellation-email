package domain

import (
	"math/rand/v2"
	"time"
)

// MessageState is the state of a message.
type MessageState string

// The states of a message. They are the states of the contract.
const (
	StateQueued        MessageState = "queued"
	StateSending       MessageState = "sending"
	StateSent          MessageState = "sent"
	StatePartiallySent MessageState = "partially_sent"
	StateFailed        MessageState = "failed"
	StateSuppressed    MessageState = "suppressed"
)

// RecipientState is the state of one recipient of a message. The send path sets
// the first 4 states. The delivery notifications of a provider set the last 3.
type RecipientState string

// The states of a recipient.
const (
	RecipientPending    RecipientState = "pending"
	RecipientSent       RecipientState = "sent"
	RecipientFailed     RecipientState = "failed"
	RecipientSuppressed RecipientState = "suppressed"
	RecipientDelivered  RecipientState = "delivered"
	RecipientBounced    RecipientState = "bounced"
	RecipientComplained RecipientState = "complained"
)

// RecipientKind is the kind of a recipient.
type RecipientKind string

// The kinds of a recipient.
const (
	KindTo  RecipientKind = "to"
	KindCc  RecipientKind = "cc"
	KindBcc RecipientKind = "bcc"
)

// Failure codes of a failed message. They are the values of the contract.
const (
	FailureCodePermanentRejection = "permanent_rejection"
	FailureCodeAttemptsExhausted  = "attempts_exhausted"
	FailureCodeExpired            = "expired"
)

// Bounce types that the service stores for a recipient that failed in the send
// path. The API shows a bounce type only for a recipient with a bounce.
const (
	BouncePermanent = "permanent"
	BounceTransient = "transient"
)

// MaxRecipients is the largest number of recipients of one message.
const MaxRecipients = 50

// Recipient is one recipient of a message.
type Recipient struct {
	Address    Address
	Kind       RecipientKind
	State      RecipientState
	BounceType string
}

// Message is a message of the service. Subject, Text, and HTML are the rendered
// content.
type Message struct {
	ID        MessageID
	SenderApp string
	State     MessageState
	From      Address
	FromName  string
	ReplyTo   Address
	Subject   string
	Text      string
	// HTML is nil when the message has no HTML part.
	HTML        *string
	TemplateKey string
	InReplyTo   string
	References  []string
	Recipients  []Recipient

	Attempts      int
	SendAt        time.Time
	NextAttemptAt time.Time
	SentAt        *time.Time
	FailureCode   string
	// Ref and MessageIDHeader come from the result of the provider.
	Ref             ProviderRef
	MessageIDHeader string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// RetryPolicy gives the retry rules of the send (decision D12).
type RetryPolicy struct {
	// Base is the delay before the second attempt, before the jitter.
	Base time.Duration
	// Max is the largest delay.
	Max time.Duration
	// Attempts is the largest number of attempts.
	Attempts int
	// MaxAge is the age of a message, from its send time, after which the
	// service does not send it.
	MaxAge time.Duration
}

// Backoff returns the delay after attempt n (the first attempt is 1). It is
// full jitter: rnd (a value from 0 to less than 1) times the smaller of Max and
// Base * 2^(n-1).
func (p RetryPolicy) Backoff(attempt int, rnd func() float64) time.Duration {
	if rnd == nil {
		rnd = rand.Float64
	}
	if attempt < 1 {
		attempt = 1
	}
	ceiling := p.Max
	// The check stops the shift before it can overflow.
	if attempt-1 < 62 && p.Base > 0 && p.Base <= p.Max>>(attempt-1) {
		ceiling = p.Base << (attempt - 1)
	}
	return time.Duration(rnd() * float64(ceiling))
}

// SendEnv is the environment of a state change: the time, the retry rules, and
// the sources of an ID and of random numbers.
type SendEnv struct {
	Now    time.Time
	Policy RetryPolicy
	// NewID makes the ID of a new suppression.
	NewID func() string
	// Rand returns a random number from 0 to less than 1. A nil value uses
	// math/rand/v2.
	Rand func() float64
}

// Event types of the messages that this version writes.
const (
	EventMessageSent       = "email.message.sent"
	EventMessageFailed     = "email.message.failed"
	EventMessageSuppressed = "email.message.suppressed"
)

// MessageEvent is an event about a message. It has no address, no subject, and
// no content.
type MessageEvent struct {
	Type           string
	MessageID      MessageID
	SenderApp      string
	RecipientCount int
	// Attempt is the number of the attempt. The type suppressed does not use it.
	Attempt int
	// FailureCode is set for the type failed.
	FailureCode string
	// BounceType is set for the type bounced.
	BounceType string
}

// Subject returns the subject of the event.
func (e MessageEvent) Subject() string { return "messages/" + string(e.MessageID) }

// Data returns the data of the event. It matches the data schema of the event
// type.
func (e MessageEvent) Data() map[string]any {
	d := map[string]any{
		"messageId": string(e.MessageID), "senderApp": e.SenderApp, "recipientCount": e.RecipientCount,
	}
	switch e.Type {
	case EventMessageSent:
		d["attempt"] = e.Attempt
	case EventMessageFailed:
		d["attempt"] = e.Attempt
		d["failureCode"] = e.FailureCode
	case EventMessageBounced:
		d["bounceType"] = e.BounceType
	}
	return d
}

// Audit data of a suppression that a send result makes.
const (
	ActionSuppressionCreate = "email:suppression:create"
	TargetSuppression       = "suppression"
	SourceSendResult        = "send_result"
)

// AuditNote is an audit entry that a state change needs. It has no address.
type AuditNote struct {
	Action     string
	TargetType string
	TargetID   string
	Summary    string
	Details    map[string]any
}

// SendOutcome is the result of a state change of a message: the new message, the
// new suppressions, the events, and the audit entries. A store writes all of it
// in one transaction.
type SendOutcome struct {
	Message      Message
	Suppressions []Suppression
	Events       []MessageEvent
	Notes        []AuditNote
	// Retry is true when the message needs another attempt at
	// Message.NextAttemptAt.
	Retry bool
}

func (m Message) clone() Message {
	m.Recipients = append([]Recipient(nil), m.Recipients...)
	return m
}

// Pending returns the addresses of the recipients with the state pending.
func (m Message) Pending() []Address {
	var out []Address
	for _, r := range m.Recipients {
		if r.State == RecipientPending {
			out = append(out, r.Address)
		}
	}
	return out
}

// Begin sets the state sending and adds 1 to the attempts.
func (m Message) Begin(now time.Time) Message {
	m = m.clone()
	m.State = StateSending
	m.Attempts++
	m.UpdatedAt = now
	return m
}

// Expired tells whether the send time of the message is more than the maximum
// age ago.
func (m Message) Expired(p RetryPolicy, now time.Time) bool {
	return p.MaxAge > 0 && now.Sub(m.SendAt) > p.MaxAge
}

// Suppress sets each pending recipient whose address is in suppressed to
// suppressed. The keys of suppressed are addresses in lower case (AddressKey).
// If no recipient is pending after that, the message gets its final state. If all
// recipients are suppressed, the outcome has the event suppressed.
func (m Message) Suppress(suppressed map[string]bool, env SendEnv) SendOutcome {
	m = m.clone()
	for i := range m.Recipients {
		r := &m.Recipients[i]
		if r.State == RecipientPending && suppressed[AddressKey(string(r.Address))] {
			r.State = RecipientSuppressed
		}
	}
	m.UpdatedAt = env.Now
	out := SendOutcome{Message: m}
	if len(m.Pending()) == 0 {
		out.finish(env, 0, 0, false)
	}
	return out
}

// ApplyResult applies the result of a send to the pending recipients (decisions
// D13 and D14). An accepted recipient becomes sent. A recipient with a permanent
// rejection becomes failed, and a rejection mailbox_gone adds a suppression with
// the reason bounce. A recipient with a transient rejection stays pending.
func (m Message) ApplyResult(res SendResult, env SendEnv) SendOutcome {
	m = m.clone()
	rejected := make(map[string]RejectionKind, len(res.Rejected))
	for _, r := range res.Rejected {
		rejected[AddressKey(string(r.Address))] = r.Kind
	}
	out := SendOutcome{}
	accepted, failed := 0, 0
	for i := range m.Recipients {
		r := &m.Recipients[i]
		if r.State != RecipientPending {
			continue
		}
		switch rejected[AddressKey(string(r.Address))] {
		case "":
			r.State = RecipientSent
			accepted++
		case RejectionTransient:
		case RejectionMailboxGone:
			r.State, r.BounceType = RecipientFailed, BouncePermanent
			failed++
			out.addSuppression(m.ID, r.Address, env)
		default:
			r.State, r.BounceType = RecipientFailed, BouncePermanent
			failed++
		}
	}
	m.Ref = res.Ref
	if res.MessageIDHeader != "" {
		m.MessageIDHeader = res.MessageIDHeader
	}
	if accepted > 0 && m.SentAt == nil {
		t := env.Now
		m.SentAt = &t
	}
	m.UpdatedAt = env.Now
	out.Message = m
	out.finish(env, accepted, failed, false)
	return out
}

// ApplyError applies the failure of a send. A permanent failure makes each
// pending recipient failed. A transient failure and a failure of the provider
// keep the recipients pending.
func (m Message) ApplyError(e *SendError, env SendEnv) SendOutcome {
	m = m.clone()
	failed := 0
	if e != nil && e.Kind == FailurePermanent {
		failed = m.failPending(BouncePermanent)
	}
	m.UpdatedAt = env.Now
	out := SendOutcome{Message: m}
	out.finish(env, 0, failed, false)
	return out
}

// Expire makes each pending recipient failed, because the message is too old.
func (m Message) Expire(env SendEnv) SendOutcome {
	m = m.clone()
	failed := m.failPending(BounceTransient)
	m.UpdatedAt = env.Now
	out := SendOutcome{Message: m}
	out.finish(env, 0, failed, true)
	return out
}

// TooLarge makes each pending recipient failed, because the message is larger
// than the limit of the provider. A new attempt cannot succeed.
func (m Message) TooLarge(env SendEnv) SendOutcome {
	m = m.clone()
	failed := m.failPending(BouncePermanent)
	m.UpdatedAt = env.Now
	out := SendOutcome{Message: m}
	out.finish(env, 0, failed, false)
	return out
}

func (m *Message) failPending(bounce string) int {
	n := 0
	for i := range m.Recipients {
		if r := &m.Recipients[i]; r.State == RecipientPending {
			r.State, r.BounceType = RecipientFailed, bounce
			n++
		}
	}
	return n
}

func (o *SendOutcome) addSuppression(id MessageID, a Address, env SendEnv) {
	s := Suppression{
		ID: env.NewID(), Address: string(a), Reason: ReasonBounce, MessageID: string(id), CreatedAt: env.Now,
	}
	o.Suppressions = append(o.Suppressions, s)
	o.Notes = append(o.Notes, AuditNote{
		Action: ActionSuppressionCreate, TargetType: TargetSuppression, TargetID: s.ID, Summary: "Suppression created",
		Details: map[string]any{"suppressionId": s.ID, "reason": ReasonBounce, "source": SourceSendResult},
	})
}

// finish decides what happens after a change of the recipients. accepted and
// failed are the recipients that became sent and failed in this change. If a
// recipient is pending, the message is queued for a retry, or, if no attempt
// remains, each pending recipient becomes failed. If no recipient is pending, the
// message gets its final state. The method adds the events.
func (o *SendOutcome) finish(env SendEnv, accepted, failed int, expired bool) {
	m := &o.Message
	if len(m.Pending()) > 0 {
		if m.Attempts < env.Policy.Attempts {
			m.State = StateQueued
			m.NextAttemptAt = env.Now.Add(env.Policy.Backoff(m.Attempts, env.Rand))
			o.Retry = true
		} else {
			failed += m.failPending(BounceTransient)
		}
	}
	code := failureCode(m.Recipients, expired)
	if !o.Retry {
		m.State = finalState(m.Recipients)
		m.FailureCode = ""
		if m.State == StateFailed {
			m.FailureCode = code
		}
	}
	if accepted > 0 {
		o.Events = append(o.Events, MessageEvent{
			Type: EventMessageSent, MessageID: m.ID, SenderApp: m.SenderApp, RecipientCount: accepted, Attempt: m.Attempts,
		})
	}
	if failed > 0 {
		o.Events = append(o.Events, MessageEvent{
			Type: EventMessageFailed, MessageID: m.ID, SenderApp: m.SenderApp, RecipientCount: failed, Attempt: m.Attempts,
			FailureCode: code,
		})
	}
	if m.State == StateSuppressed {
		suppressed := 0
		for _, r := range m.Recipients {
			if r.State == RecipientSuppressed {
				suppressed++
			}
		}
		o.Events = append(o.Events, MessageEvent{
			Type: EventMessageSuppressed, MessageID: m.ID, SenderApp: m.SenderApp, RecipientCount: suppressed,
		})
	}
}

// failureCode gives the failure code of a message with a failed recipient. A
// permanent rejection or a permanent error gives permanent_rejection. An expired
// message gives expired. Each other case gives attempts_exhausted.
func failureCode(rs []Recipient, expired bool) string {
	for _, r := range rs {
		if r.State == RecipientFailed && r.BounceType == BouncePermanent {
			return FailureCodePermanentRejection
		}
	}
	if expired {
		return FailureCodeExpired
	}
	return FailureCodeAttemptsExhausted
}

// finalState gives the state of a message that has no pending recipient. A
// suppressed recipient does not count.
func finalState(rs []Recipient) MessageState {
	var sent, failed int
	for _, r := range rs {
		switch r.State {
		case RecipientSent:
			sent++
		case RecipientFailed:
			failed++
		}
	}
	switch {
	case sent+failed == 0:
		return StateSuppressed
	case failed == 0:
		return StateSent
	case sent == 0:
		return StateFailed
	default:
		return StatePartiallySent
	}
}
