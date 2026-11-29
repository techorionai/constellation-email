package domain

import (
	"time"
)

// Verdict is the result of one check of an inbound message that the provider
// ran. It has the values of the contract type InboundVerdict.
type Verdict string

// The values of a Verdict.
const (
	VerdictPass        Verdict = "pass"
	VerdictFail        Verdict = "fail"
	VerdictGray        Verdict = "gray"
	VerdictNone        Verdict = "none"
	VerdictUnavailable Verdict = "unavailable"
)

// Valid tells whether v is one of the 5 values.
func (v Verdict) Valid() bool {
	switch v {
	case VerdictPass, VerdictFail, VerdictGray, VerdictNone, VerdictUnavailable:
		return true
	}
	return false
}

// Verdicts are the checks of an inbound message that the provider ran.
type Verdicts struct {
	Spam  Verdict `json:"spam"`
	Virus Verdict `json:"virus"`
	SPF   Verdict `json:"spf"`
	DKIM  Verdict `json:"dkim"`
	DMARC Verdict `json:"dmarc"`
}

// Normalize gives the value none to each value that is not valid.
func (v Verdicts) Normalize() Verdicts {
	fix := func(x Verdict) Verdict {
		if x.Valid() {
			return x
		}
		return VerdictNone
	}
	return Verdicts{Spam: fix(v.Spam), Virus: fix(v.Virus), SPF: fix(v.SPF), DKIM: fix(v.DKIM), DMARC: fix(v.DMARC)}
}

// ContentRef points to a message that the provider stored. Location is an
// opaque text that only the adapter of the provider reads.
type ContentRef struct {
	Provider string
	Location string
}

// InboundContent is the message of a receipt. Exactly one field is set. Raw is a
// message that came in the notification. Ref is a message that the provider
// stored.
type InboundContent struct {
	Raw []byte
	Ref *ContentRef
}

// MaxInboundRecipients is the largest number of envelope recipients of a
// receipt.
const MaxInboundRecipients = 100

// InboundReceipt is the result of a decoder for a received message. It has the
// types of the domain only. It has no subject and no header value.
type InboundReceipt struct {
	// NotificationID is a value from the authenticated part of the notification.
	NotificationID string
	// ProviderRef has the provider key and the provider message ID. The pair is
	// unique for a received message.
	ProviderRef ProviderRef
	ReceivedAt  time.Time
	// Recipients are the envelope recipients. A receipt has 1 to 100.
	Recipients []Address
	Verdicts   Verdicts
	Content    InboundContent
}

// InboundState is the state of a stored inbound message.
type InboundState string

// The states of a stored inbound message.
const (
	InboundPending   InboundState = "pending"
	InboundAvailable InboundState = "available"
	InboundFailed    InboundState = "failed"
)

// Failure codes of an inbound message with the state failed.
const (
	InboundFetchFailed     = "fetch_failed"
	InboundContentNotFound = "content_not_found"
	InboundTooLarge        = "too_large"
	InboundContentRefused  = "content_refused"
	InboundUnreadable      = "unreadable"
	InboundVirusDetected   = "virus_detected"
)

// Event type, audit action, and target type of an inbound message.
const (
	EventInboundReceived     = "email.inbound.received"
	AuditInboundMessageRead  = "email:inbound_message:read"
	TargetInboundMessage     = "inbound_message"
	InboundChangeReceived    = "inbound_received"
	inboundSubjectPathPrefix = "inbound-messages/"
)

// InboundSubject returns the event subject of an inbound message.
func InboundSubject(id string) string { return inboundSubjectPathPrefix + id }

// InboundMailbox is a mailbox of an address header.
type InboundMailbox struct {
	Address string `json:"a"`
	Name    string `json:"n,omitempty"`
}

// InboundAttachmentInfo describes an attachment of a parsed message.
type InboundAttachmentInfo struct {
	// Index is the position in the order of the MIME parts.
	Index       int    `json:"i"`
	ContentType string `json:"t"`
	// Filename is the safe name. It is empty if the part has no name.
	Filename  string `json:"f,omitempty"`
	ContentID string `json:"c,omitempty"`
	Inline    bool   `json:"l,omitempty"`
	SizeBytes int64  `json:"s"`
}

// InboundMessage is the parsed form of an inbound message. The parser makes it
// from the raw message. Each text value follows the rules of the contract.
type InboundMessage struct {
	From, Sender, ReplyTo, To, Cc []InboundMailbox
	Subject                       string
	Date                          *time.Time
	// MessageID is the Message-ID header, InReplyTo is the In-Reply-To header.
	MessageID  string
	InReplyTo  string
	References []string
	// AutoSubmitted is true if the header Auto-Submitted is present and not no
	// (RFC 3834).
	AutoSubmitted bool
	// IsReply is true if In-Reply-To or References is present.
	IsReply       bool
	Text          string
	HTML          string
	HasText       bool
	HasHTML       bool
	TextTruncated bool
	HTMLTruncated bool
	Attachments   []InboundAttachmentInfo
}

// InboundEvent is the event email.inbound.received. It has no address, no
// subject, no header value, and no content.
type InboundEvent struct {
	ID              string
	RecipientCount  int
	SizeBytes       int64
	AttachmentCount int
	HasText         bool
	HasHTML         bool
	IsReply         bool
	AutoSubmitted   bool
	Verdicts        Verdicts
}

// Subject returns the subject of the event.
func (e InboundEvent) Subject() string { return InboundSubject(e.ID) }

// Data returns the data of the event. It matches the data schema of the event
// type.
func (e InboundEvent) Data() map[string]any {
	return map[string]any{
		"inboundMessageId": e.ID, "recipientCount": e.RecipientCount, "sizeBytes": e.SizeBytes,
		"attachmentCount": e.AttachmentCount, "hasText": e.HasText, "hasHtml": e.HasHTML,
		"isReply": e.IsReply, "autoSubmitted": e.AutoSubmitted,
		"verdicts": map[string]any{
			"spam": string(e.Verdicts.Spam), "virus": string(e.Verdicts.Virus), "spf": string(e.Verdicts.SPF),
			"dkim": string(e.Verdicts.DKIM), "dmarc": string(e.Verdicts.DMARC),
		},
	}
}
