package memorysender_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/adapters/memorysender"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/mailsender"
	"github.com/techorionai/constellation-email/internal/ports/mailsender/sendertest"
)

// U7: the contract test suite with the in-memory adapter. C1 to C13 pass, and
// none is skipped.
func TestU7_ContractSuite(t *testing.T) {
	var sender *memorysender.Sender
	h := sendertest.Harness{
		New: func(t *testing.T) mailsender.Sender {
			sender = &memorysender.Sender{Timeout: time.Second}
			sender.Reject("gone@example.test", domain.RejectionMailboxGone)
			sender.Reject("busy@example.test", domain.RejectionTransient)
			return sender
		},
		Received: func(context.Context) ([]sendertest.Received, error) {
			var out []sendertest.Received
			for _, m := range sender.Sent() {
				r := sendertest.Received{EnvelopeFrom: string(m.From), Raw: m.Raw}
				r.EnvelopeTo = memorysender.Addresses(m)
				out = append(out, r)
			}
			return out, nil
		},
		Stop:          func(t *testing.T) { sender.SetStopped(true) },
		Stall:         func(t *testing.T) { sender.SetStalled(true) },
		RejectAddress: "gone@example.test",
		DeferAddress:  "busy@example.test",
		Timeout:       time.Second,
	}
	sendertest.Run(t, h)
}

// U3: the case C10 uses NewLarge when the harness sets it. The case C11 uses New.
func TestU3_ContractSuiteUsesNewLarge(t *testing.T) {
	var sender *memorysender.Sender
	var mu sync.Mutex
	large := map[string]int{}
	normal := map[string]int{}
	build := func(t *testing.T) *memorysender.Sender {
		sender = &memorysender.Sender{Timeout: time.Second}
		sender.Reject("gone@example.test", domain.RejectionMailboxGone)
		sender.Reject("busy@example.test", domain.RejectionTransient)
		return sender
	}
	sendertest.Run(t, sendertest.Harness{
		New: func(t *testing.T) mailsender.Sender {
			mu.Lock()
			normal[t.Name()]++
			mu.Unlock()
			return build(t)
		},
		NewLarge: func(t *testing.T) mailsender.Sender {
			mu.Lock()
			large[t.Name()]++
			mu.Unlock()
			return build(t)
		},
		Received: func(context.Context) ([]sendertest.Received, error) {
			var out []sendertest.Received
			for _, m := range sender.Sent() {
				r := sendertest.Received{EnvelopeFrom: string(m.From), Raw: m.Raw}
				r.EnvelopeTo = memorysender.Addresses(m)
				out = append(out, r)
			}
			return out, nil
		},
		Stop:          func(t *testing.T) { sender.SetStopped(true) },
		Stall:         func(t *testing.T) { sender.SetStalled(true) },
		RejectAddress: "gone@example.test",
		DeferAddress:  "busy@example.test",
		Timeout:       time.Second,
	})
	mu.Lock()
	defer mu.Unlock()
	var c10, c11 string
	for name := range large {
		if strings.HasSuffix(name, "C10_limits") {
			c10 = name
		}
	}
	for name := range normal {
		if strings.HasSuffix(name, "C11_provider_does_not_answer") {
			c11 = name
		}
	}
	if c10 == "" || large[c10] != 1 || normal[c10] != 0 {
		t.Errorf("C10 did not use NewLarge exactly once: large=%v normal=%v", large, normal)
	}
	if c11 == "" || normal[c11] != 1 || large[c11] != 0 {
		t.Errorf("C11 did not use New exactly once: large=%v normal=%v", large, normal)
	}
	if len(large) != 1 {
		t.Errorf("NewLarge was called by %d cases, want 1", len(large))
	}
}
