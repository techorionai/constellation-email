package domain

import "strings"

// Address is an email address as a domain value. The send types use it, so that
// a provider adapter does not need a type of its own for an address.
type Address string

// MessageID is the ID of a message, a UUID in lower case text form.
type MessageID string

// ProviderRef is an opaque reference of a provider to a sent message. The
// domain does not read it. The service stores it.
type ProviderRef struct {
	Provider string
	ID       string
}

// RejectionKind says why a provider rejected one recipient.
type RejectionKind string

// The rejection kinds. mailbox_gone is a permanent rejection because the
// mailbox does not exist. permanent is another permanent rejection, for example
// a policy refusal. transient is a temporary rejection.
const (
	RejectionMailboxGone RejectionKind = "mailbox_gone"
	RejectionPermanent   RejectionKind = "permanent"
	RejectionTransient   RejectionKind = "transient"
)

// RecipientRejection is the rejection of one recipient by a provider.
type RecipientRejection struct {
	Address Address
	Kind    RejectionKind
}

// SendResult is the result of a send that the provider accepted for at least
// one recipient, or that the provider accepted with rejections.
type SendResult struct {
	// Ref is the reference of the provider to the message.
	Ref ProviderRef
	// MessageIDHeader is the Message-ID header that the provider sent. The
	// provider can replace the header that the service made.
	MessageIDHeader string
	// Rejected are the recipients that the provider rejected. Each other
	// recipient of the send is accepted.
	Rejected []RecipientRejection
}

// SendFailureKind is the kind of a failure of the send as a whole.
type SendFailureKind string

// The failure kinds. transient is a temporary failure of the send.
// provider_unavailable is an error of the configuration or of the account of the
// provider, for example authentication, TLS, or a suspended account. permanent
// is a refusal of this message.
const (
	FailureTransient           SendFailureKind = "transient"
	FailureProviderUnavailable SendFailureKind = "provider_unavailable"
	FailurePermanent           SendFailureKind = "permanent"
)

// Reasons of a SendError. A reason is a fixed code of an adapter. It goes to the
// logs only. A provider can use other codes of the same form.
const (
	ReasonConnectionFailed = "connection_failed"
	ReasonTimeout          = "timeout"
	ReasonTLSFailed        = "tls_failed"
	ReasonAuthFailed       = "auth_failed"
	ReasonPolicyRefused    = "policy_refused"
	ReasonSenderNotAllowed = "sender_not_allowed"
	ReasonMessageRejected  = "message_rejected"
	ReasonMessageTooLarge  = "message_too_large"
	ReasonTemporary        = "temporary_failure"
)

// SendError is the failure of a send. It has the kind and a fixed reason code,
// and no text of the provider, because that text can have an address.
type SendError struct {
	Kind   SendFailureKind
	Reason string
}

// Error returns the kind and the reason code.
func (e *SendError) Error() string {
	var b strings.Builder
	b.WriteString("send failed: ")
	b.WriteString(string(e.Kind))
	if e.Reason != "" {
		b.WriteString(" (")
		b.WriteString(e.Reason)
		b.WriteString(")")
	}
	return b.String()
}
