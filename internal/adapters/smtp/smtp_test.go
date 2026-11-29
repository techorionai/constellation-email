package smtp_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/adapters/smtp"
	"github.com/techorionai/constellation-email/internal/adapters/smtp/smtptest"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/mailsender"
	"github.com/techorionai/constellation-email/internal/ports/mailsender/sendertest"
)

func newSender(t *testing.T, srv *smtptest.Server, mutate func(*smtp.Config)) *smtp.Sender {
	t.Helper()
	return newSenderTimeout(t, srv, 2*time.Second, mutate)
}

func newSenderTimeout(t *testing.T, srv *smtptest.Server, timeout time.Duration, mutate func(*smtp.Config)) *smtp.Sender {
	t.Helper()
	host, port := srv.Addr()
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

func rcptReply(gone, busy string) func(string) string {
	return func(to string) string {
		switch to {
		case gone:
			return "550 5.1.1 <" + to + ">: Recipient address rejected: User unknown"
		case busy:
			return "450 4.2.0 <" + to + ">: Mailbox busy"
		}
		return ""
	}
}

// I1 (the part with the test server of the process): the contract suite with the
// SMTP adapter. The server gives all optional functions, so no case is skipped.
func TestContractSuiteWithTestServer(t *testing.T) {
	var srv *smtptest.Server
	sendertest.Run(t, sendertest.Harness{
		New: func(t *testing.T) mailsender.Sender {
			srv = smtptest.Start(t, smtptest.Options{Rcpt: rcptReply("gone@example.test", "busy@example.test")})
			return newSender(t, srv, nil)
		},
		NewLarge: func(t *testing.T) mailsender.Sender {
			srv = smtptest.Start(t, smtptest.Options{Rcpt: rcptReply("gone@example.test", "busy@example.test")})
			return newSenderTimeout(t, srv, 30*time.Second, nil)
		},
		Received: func(context.Context) ([]sendertest.Received, error) {
			var out []sendertest.Received
			for _, m := range srv.Messages() {
				out = append(out, sendertest.Received{EnvelopeFrom: m.From, EnvelopeTo: m.To, Raw: m.Raw})
			}
			return out, nil
		},
		Stop:          func(*testing.T) { srv.Close() },
		Stall:         func(*testing.T) { srv.SetStall(true) },
		RejectAddress: "gone@example.test",
		DeferAddress:  "busy@example.test",
		Timeout:       2 * time.Second,
	})
}

func msg(to ...domain.Address) mailsender.OutboundMessage {
	if len(to) == 0 {
		to = []domain.Address{"to@example.test"}
	}
	raw := []byte("From: s@example.test\r\nTo: to@example.test\r\nSubject: x\r\nMessage-ID: <1@example.test>\r\n\r\nbody\r\n")
	return mailsender.OutboundMessage{MessageID: "id", From: "s@example.test", Recipients: to, Raw: raw}
}

func sendError(t *testing.T, err error, kind domain.SendFailureKind, reason string) {
	t.Helper()
	var se *domain.SendError
	if !errors.As(err, &se) {
		t.Fatalf("error = %v, want a *domain.SendError", err)
	}
	if se.Kind != kind || (reason != "" && se.Reason != reason) {
		t.Fatalf("send error = %s/%s, want %s/%s", se.Kind, se.Reason, kind, reason)
	}
	if strings.Contains(se.Error(), "@") || strings.Contains(strings.ToLower(se.Error()), "victim") {
		t.Fatalf("the error text has data of the reply: %s", se.Error())
	}
}

// U8: the map of the replies and the errors of the server to the domain types.
func TestU8_ErrorMap(t *testing.T) {
	ctx := context.Background()
	t.Run("421 at connect is transient", func(t *testing.T) {
		srv := smtptest.Start(t, smtptest.Options{Greeting: "421 4.3.2 busy"})
		_, err := newSender(t, srv, nil).Send(ctx, msg())
		sendError(t, err, domain.FailureTransient, "")
	})
	t.Run("a reset connection is transient", func(t *testing.T) {
		srv := smtptest.Start(t, smtptest.Options{ResetAfterGreeting: true})
		_, err := newSender(t, srv, nil).Send(ctx, msg())
		sendError(t, err, domain.FailureTransient, domain.ReasonConnectionFailed)
	})
	for _, tc := range []struct {
		reply string
		kind  domain.RejectionKind
	}{
		{"450 4.2.0 <victim@example.test> busy", domain.RejectionTransient},
		{"452 4.2.2 <victim@example.test> full", domain.RejectionTransient},
		{"550 5.1.1 <victim@example.test> no user", domain.RejectionMailboxGone},
		{"550 5.1.10 no domain", domain.RejectionMailboxGone},
		{"554 5.2.1 disabled", domain.RejectionPermanent},
		{"550 no enhanced code", domain.RejectionPermanent},
	} {
		t.Run("RCPT "+tc.reply[:3]+" "+string(tc.kind), func(t *testing.T) {
			srv := smtptest.Start(t, smtptest.Options{Rcpt: func(string) string { return tc.reply }})
			res, err := newSender(t, srv, nil).Send(ctx, msg("a@example.test", "b@example.test"))
			if err != nil {
				t.Fatalf("send: %v", err)
			}
			if len(res.Rejected) != 2 || res.Rejected[0].Kind != tc.kind {
				t.Fatalf("rejected = %+v, want kind %s", res.Rejected, tc.kind)
			}
			if len(srv.Messages()) != 0 {
				t.Fatal("the adapter sent DATA although the server rejected each recipient")
			}
		})
	}
	for _, tc := range []struct {
		reply string
		kind  domain.SendFailureKind
	}{
		{"451 4.3.0 <victim@example.test> try later", domain.FailureTransient},
		{"552 5.2.2 <victim@example.test> mailbox full", domain.FailurePermanent},
		{"554 5.6.0 <victim@example.test> refused", domain.FailurePermanent},
	} {
		t.Run("end of data "+tc.reply[:3], func(t *testing.T) {
			srv := smtptest.Start(t, smtptest.Options{End: func([]byte) string { return tc.reply }})
			_, err := newSender(t, srv, nil).Send(ctx, msg())
			sendError(t, err, tc.kind, "")
		})
	}
	t.Run("a refusal of MAIL is permanent", func(t *testing.T) {
		srv := smtptest.Start(t, smtptest.Options{Mail: func(string) string { return "553 5.1.8 sender refused" }})
		_, err := newSender(t, srv, nil).Send(ctx, msg())
		sendError(t, err, domain.FailurePermanent, "")
	})
	for _, tc := range []struct {
		reply  string
		reason string
	}{
		{"554 5.7.1 relay access denied", domain.ReasonPolicyRefused},
		{"550 5.7.1 <victim@example.test> not authorized", domain.ReasonPolicyRefused},
		{"530 5.7.0 authentication required", domain.ReasonAuthFailed},
		{"535 5.7.8 authentication failed", domain.ReasonAuthFailed},
	} {
		// R1: a refusal of the relay or of the account at RCPT is a problem of the
		// provider, not of the recipient.
		t.Run("RCPT "+tc.reply[:3]+" "+tc.reason+" is a failure of the provider", func(t *testing.T) {
			srv := smtptest.Start(t, smtptest.Options{Rcpt: func(string) string { return tc.reply }})
			res, err := newSender(t, srv, nil).Send(ctx, msg("a@example.test"))
			sendError(t, err, domain.FailureProviderUnavailable, tc.reason)
			if len(res.Rejected) != 0 {
				t.Fatalf("rejected = %+v, want none", res.Rejected)
			}
		})
	}
	// R6: only a 5xx reply to AUTH is an authentication failure.
	for _, tc := range []struct {
		name   string
		auth   string
		kind   domain.SendFailureKind
		reason string
	}{
		{"a 535 reply", "535 5.7.8 authentication failed", domain.FailureProviderUnavailable, domain.ReasonAuthFailed},
		{"a 504 reply", "504 5.5.4 mechanism not supported", domain.FailureProviderUnavailable, domain.ReasonAuthFailed},
		{"a 454 reply", "454 4.7.0 temporary authentication failure", domain.FailureTransient, domain.ReasonTemporary},
		{"a reset connection", "RESET", domain.FailureTransient, domain.ReasonConnectionFailed},
	} {
		t.Run("AUTH "+tc.name, func(t *testing.T) {
			cert := smtptest.NewCertificate(t)
			srv := smtptest.Start(t, smtptest.Options{TLS: cert.Config, Username: "user", Password: "right", Auth: func() string { return tc.auth }})
			s := newSender(t, srv, func(c *smtp.Config) {
				c.TLS, c.CAFile, c.Username, c.Password = smtp.TLSStartTLS, cert.CAFile, "user", "right"
			})
			_, err := s.Send(ctx, msg())
			sendError(t, err, tc.kind, tc.reason)
		})
	}
	t.Run("535 is a failure of the provider", func(t *testing.T) {
		cert := smtptest.NewCertificate(t)
		srv := smtptest.Start(t, smtptest.Options{TLS: cert.Config, Username: "user", Password: "right"})
		s := newSender(t, srv, func(c *smtp.Config) {
			c.TLS, c.CAFile, c.Username, c.Password = smtp.TLSStartTLS, cert.CAFile, "user", "wrong"
		})
		_, err := s.Send(ctx, msg())
		sendError(t, err, domain.FailureProviderUnavailable, domain.ReasonAuthFailed)
	})
	t.Run("a TLS error is a failure of the provider", func(t *testing.T) {
		cert := smtptest.NewCertificate(t)
		srv := smtptest.Start(t, smtptest.Options{TLS: cert.Config})
		// No CA file: the client does not trust the certificate.
		s := newSender(t, srv, func(c *smtp.Config) { c.TLS = smtp.TLSStartTLS })
		_, err := s.Send(ctx, msg())
		sendError(t, err, domain.FailureProviderUnavailable, domain.ReasonTLSFailed)
	})
	t.Run("a server with no STARTTLS is a failure of the provider", func(t *testing.T) {
		srv := smtptest.Start(t, smtptest.Options{})
		s := newSender(t, srv, func(c *smtp.Config) { c.TLS = smtp.TLSStartTLS })
		_, err := s.Send(ctx, msg())
		sendError(t, err, domain.FailureProviderUnavailable, domain.ReasonTLSFailed)
	})
	t.Run("STARTTLS and auth work with the right password", func(t *testing.T) {
		cert := smtptest.NewCertificate(t)
		srv := smtptest.Start(t, smtptest.Options{TLS: cert.Config, Username: "user", Password: "right"})
		s := newSender(t, srv, func(c *smtp.Config) {
			c.TLS, c.CAFile, c.Username, c.Password = smtp.TLSStartTLS, cert.CAFile, "user", "right"
		})
		if _, err := s.Send(ctx, msg()); err != nil {
			t.Fatalf("send: %v", err)
		}
		if len(srv.Messages()) != 1 {
			t.Fatalf("messages = %d, want 1", len(srv.Messages()))
		}
	})
	t.Run("implicit TLS works", func(t *testing.T) {
		cert := smtptest.NewCertificate(t)
		srv := smtptest.Start(t, smtptest.Options{TLS: cert.Config, ImplicitTLS: true})
		s := newSender(t, srv, func(c *smtp.Config) { c.TLS, c.CAFile = smtp.TLSImplicit, cert.CAFile })
		if _, err := s.Send(ctx, msg()); err != nil {
			t.Fatalf("send: %v", err)
		}
	})
	t.Run("SIZE less than the message gives message_too_large and no DATA", func(t *testing.T) {
		var data atomic.Int32
		srv := smtptest.Start(t, smtptest.Options{Size: 10, Data: func() string { data.Add(1); return "" }})
		_, err := newSender(t, srv, nil).Send(ctx, msg())
		sendError(t, err, domain.FailurePermanent, domain.ReasonMessageTooLarge)
		if data.Load() != 0 {
			t.Fatal("the adapter sent DATA")
		}
	})
	t.Run("a message over the own limit gives message_too_large", func(t *testing.T) {
		srv := smtptest.Start(t, smtptest.Options{})
		m := msg()
		m.Raw = make([]byte, 4<<20+1)
		_, err := newSender(t, srv, nil).Send(ctx, m)
		sendError(t, err, domain.FailurePermanent, domain.ReasonMessageTooLarge)
	})
}

func TestNewChecksTheConfig(t *testing.T) {
	base := smtp.Config{Host: "mail.example.test", Port: 587, TLS: smtp.TLSStartTLS}
	for name, mutate := range map[string]func(*smtp.Config){
		"no host":                 func(c *smtp.Config) { c.Host = "" },
		"port 0":                  func(c *smtp.Config) { c.Port = 0 },
		"unknown TLS mode":        func(c *smtp.Config) { c.TLS = "tls13" },
		"none with no allow flag": func(c *smtp.Config) { c.TLS = smtp.TLSNone },
		"auth with none":          func(c *smtp.Config) { c.TLS, c.AllowInsecure, c.Username = smtp.TLSNone, true, "u" },
		"timeout too small":       func(c *smtp.Config) { c.Timeout = time.Millisecond },
		"size too small":          func(c *smtp.Config) { c.MaxMessageBytes = 1024 },
		"missing CA file":         func(c *smtp.Config) { c.CAFile = "/does/not/exist.pem" },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := base
			mutate(&cfg)
			if _, err := smtp.New(cfg); err == nil {
				t.Fatal("New must fail")
			}
		})
	}
	if _, err := smtp.New(base); err != nil {
		t.Fatalf("a valid config: %v", err)
	}
}
