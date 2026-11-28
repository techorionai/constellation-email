package memorysender_test

import (
	"context"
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
