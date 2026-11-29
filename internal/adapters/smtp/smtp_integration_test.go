//go:build integration

package smtp_test

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/adapters/smtp"
	"github.com/techorionai/constellation-email/internal/adapters/smtp/smtptest"
	"github.com/techorionai/constellation-email/internal/ports/mailsender"
	"github.com/techorionai/constellation-email/internal/ports/mailsender/sendertest"
	"github.com/techorionai/constellation-email/resources/test/testserver"
)

// harness makes the harness of the contract suite for a Mailpit container. The
// sender connects through a proxy, so that a case can stop the provider or make it
// give no answer. Mailpit cannot reject a recipient with a 4xx reply, so the
// case C13 is skipped here. The run with the test server of the process covers it.
func harness(t *testing.T, mp *testserver.Mailpit, mutate func(*smtp.Config)) sendertest.Harness {
	t.Helper()
	var proxy *testserver.Proxy
	newSender := func(t *testing.T, timeout time.Duration) mailsender.Sender {
		proxy = testserver.NewTCPProxy(t, mp.SMTPAddr)
		host, port := splitAddr(t, proxy.Addr())
		cfg := smtp.Config{
			Host: host, Port: port, TLS: smtp.TLSNone, AllowInsecure: true, Timeout: timeout, MaxMessageBytes: 4 << 20,
		}
		if mutate != nil {
			mutate(&cfg)
		}
		s, err := smtp.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	return sendertest.Harness{
		New: func(t *testing.T) mailsender.Sender { return newSender(t, 2*time.Second) },
		// The send of a message of the maximum size needs more time on a busy runner.
		NewLarge:      func(t *testing.T) mailsender.Sender { return newSender(t, 30*time.Second) },
		Received:      mp.Received,
		Stop:          func(*testing.T) { proxy.Stop() },
		Stall:         func(*testing.T) { proxy.SetBlackhole(true) },
		RejectAddress: "nobody@blocked.test",
		Timeout:       2 * time.Second,
	}
}

// I1: the contract suite with the SMTP adapter and Mailpit. The first run has TLS
// none with ALLOW_INSECURE. The second run has STARTTLS with a test CA and auth.
// C1 to C12 pass. C13 is skipped with a reason in the harness.
func TestI1_ContractSuiteWithMailpit(t *testing.T) {
	mp := testserver.StartMailpit(context.Background(), t, testserver.MailpitOptions{AllowedRecipients: testserver.MailpitAllowedRecipients})
	sendertest.Run(t, harness(t, mp, nil))
}

func TestI1_ContractSuiteWithMailpitSTARTTLS(t *testing.T) {
	cert := smtptest.NewCertificate(t)
	mp := testserver.StartMailpit(context.Background(), t, testserver.MailpitOptions{
		AllowedRecipients: testserver.MailpitAllowedRecipients, CertPEM: cert.CertPEM, KeyPEM: cert.KeyPEM, AuthLine: "mailer:secret-pw",
	})
	sendertest.Run(t, harness(t, mp, func(c *smtp.Config) {
		c.TLS, c.AllowInsecure, c.CAFile, c.Username, c.Password = smtp.TLSStartTLS, false, cert.CAFile, "mailer", "secret-pw"
		// The proxy has the address 127.0.0.1, and the certificate has it.
	}))
}

func splitAddr(t *testing.T, addr string) (string, int) {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	return host, n
}
