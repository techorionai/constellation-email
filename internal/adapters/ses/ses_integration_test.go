//go:build integration

package ses_test

import (
	"context"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/adapters/ses"
	"github.com/techorionai/constellation-email/internal/ports/mailsender"
	"github.com/techorionai/constellation-email/internal/ports/mailsender/sendertest"
	"github.com/techorionai/constellation-email/resources/test/testserver"
)

// sesConfig is the config of the sender for the emulator. The sender connects
// through a proxy, so that a case can stop the provider or make it give no
// answer.
func sesConfig(proxyAddr string) ses.Config {
	return ses.Config{
		Region: "us-east-1", Endpoint: "http://" + proxyAddr, AllowInsecure: true,
		AccessKeyID: "test", SecretAccessKey: "test", Timeout: 2 * time.Second, MaxMessageBytes: 4 << 20,
	}
}

// I1: the contract suite with the SES adapter and the MiniStack emulator. The
// emulator relays each message to Mailpit, and the harness reads the messages
// from Mailpit. C1 to C8 and C10 to C12 pass. C9 and C13 are skipped, because SES
// gives no rejection for each recipient at send. The option WithEmulatorMessageID
// makes the Message-ID header the value that the emulator stores. Unit test U13
// tests the production form.
func TestI1_ContractSuiteWithMiniStack(t *testing.T) {
	ms := testserver.StartMiniStack(context.Background(), t)
	var proxy *testserver.Proxy
	sendertest.Run(t, sendertest.Harness{
		New: func(t *testing.T) mailsender.Sender {
			proxy = testserver.NewTCPProxy(t, ms.Addr)
			s, err := ses.New(context.Background(), sesConfig(proxy.Addr()), ses.WithEmulatorMessageID())
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
		Received: ms.Mailpit.Received,
		Stop:     func(*testing.T) { proxy.Stop() },
		Stall:    func(*testing.T) { proxy.SetBlackhole(true) },
		// No RejectAddress and no DeferAddress: SES gives no rejection for each
		// recipient at send, so C9 and C13 are skipped.
		Timeout: 2 * time.Second,
		SkipReason: map[string]string{
			"C9":  "SES gives no rejection for each recipient at send",
			"C13": "SES gives no rejection for each recipient at send",
		},
	})
}
