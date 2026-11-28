// Package memorysender is the in-memory adapter of the provider port. It keeps
// the messages in memory. Unit tests and the proof of the contract test suite use
// it. It is not a provider for production.
package memorysender

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/mailsender"
)

// Provider is the name of the provider in the reference of a send result.
const Provider = "memory"

// Sender is an in-memory sender. A zero Sender works with the default limits.
type Sender struct {
	// Timeout is the time that a stalled send waits. It defaults to 30 seconds.
	Timeout time.Duration
	// Caps overrides the capabilities. A zero field uses the default.
	Caps mailsender.Capabilities

	mu       sync.Mutex
	sent     []mailsender.OutboundMessage
	rejected map[string]domain.RejectionKind
	err      error
	stopped  bool
	stalled  bool
	calls    int
}

var _ mailsender.Sender = (*Sender)(nil)

// Reject makes the sender reject the address with the kind.
func (s *Sender) Reject(a domain.Address, k domain.RejectionKind) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rejected == nil {
		s.rejected = map[string]domain.RejectionKind{}
	}
	s.rejected[domain.AddressKey(string(a))] = k
}

// ClearRejections removes all rejections.
func (s *Sender) ClearRejections() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejected = nil
}

// FailWith makes each send fail with err, until FailWith(nil).
func (s *Sender) FailWith(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

// SetStopped stops the provider or starts it again.
func (s *Sender) SetStopped(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = v
}

// SetStalled makes the provider give no answer, or restores it.
func (s *Sender) SetStalled(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stalled = v
}

// Sent returns the messages that the sender accepted, with the recipients that
// it accepted.
func (s *Sender) Sent() []mailsender.OutboundMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]mailsender.OutboundMessage(nil), s.sent...)
}

// Calls returns the number of calls of Send.
func (s *Sender) Calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// Capabilities returns the limits of the sender.
func (s *Sender) Capabilities() mailsender.Capabilities {
	c := s.Caps
	if c.MaxRecipients == 0 {
		c.MaxRecipients = domain.MaxRecipients
	}
	if c.MaxMessageBytes == 0 {
		c.MaxMessageBytes = 10 << 20
	}
	return c
}

// Send keeps the message in memory.
func (s *Sender) Send(ctx context.Context, msg mailsender.OutboundMessage) (domain.SendResult, error) {
	if err := ctx.Err(); err != nil {
		return domain.SendResult{}, err
	}
	s.mu.Lock()
	s.calls++
	forced, stopped, stalled := s.err, s.stopped, s.stalled
	rejected := make(map[string]domain.RejectionKind, len(s.rejected))
	for k, v := range s.rejected {
		rejected[k] = v
	}
	s.mu.Unlock()

	switch {
	case forced != nil:
		return domain.SendResult{}, forced
	case stopped:
		return domain.SendResult{}, &domain.SendError{Kind: domain.FailureTransient, Reason: domain.ReasonConnectionFailed}
	case stalled:
		timeout := s.Timeout
		if timeout == 0 {
			timeout = 30 * time.Second
		}
		t := time.NewTimer(timeout)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return domain.SendResult{}, ctx.Err()
		case <-t.C:
			return domain.SendResult{}, &domain.SendError{Kind: domain.FailureTransient, Reason: domain.ReasonTimeout}
		}
	}
	caps := s.Capabilities()
	if len(msg.Raw) > caps.MaxMessageBytes {
		return domain.SendResult{}, &domain.SendError{Kind: domain.FailurePermanent, Reason: domain.ReasonMessageTooLarge}
	}
	res := domain.SendResult{
		Ref:             domain.ProviderRef{Provider: Provider, ID: fmt.Sprintf("mem-%s", msg.MessageID)},
		MessageIDHeader: domain.HeaderMessageID(msg.Raw),
	}
	accepted := msg
	accepted.Recipients = nil
	for _, r := range msg.Recipients {
		if k, ok := rejected[domain.AddressKey(string(r))]; ok {
			res.Rejected = append(res.Rejected, domain.RecipientRejection{Address: r, Kind: k})
			continue
		}
		accepted.Recipients = append(accepted.Recipients, r)
	}
	if len(accepted.Recipients) > 0 {
		s.mu.Lock()
		s.sent = append(s.sent, accepted)
		s.mu.Unlock()
	}
	return res, nil
}

// Addresses returns the accepted recipients of a message as texts.
func Addresses(m mailsender.OutboundMessage) []string {
	out := make([]string, 0, len(m.Recipients))
	for _, r := range m.Recipients {
		out = append(out, strings.ToLower(string(r)))
	}
	return out
}
