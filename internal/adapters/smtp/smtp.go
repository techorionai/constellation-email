// Package smtp is the SMTP adapter of the provider port mailsender.Sender. It
// uses net/smtp. It maps each error and each reply of the server to the domain
// send types, and no text of a reply leaves the package (decision D25).
package smtp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/mailsender"
)

// Provider is the name of the provider in the reference of a send result.
const Provider = "smtp"

// TLS modes.
const (
	TLSStartTLS = "starttls"
	TLSImplicit = "implicit"
	TLSNone     = "none"
)

// Limits of the config.
const (
	// DefaultTimeout is the time limit of one send when the config has 0.
	DefaultTimeout     = 30 * time.Second
	MinTimeout         = time.Second
	MaxTimeout         = 120 * time.Second
	MinMaxMessageBytes = 4 << 20
	MaxMaxMessageBytes = 100 << 20
)

// Config is the config of the adapter.
type Config struct {
	Host string
	Port int
	// TLS is starttls, implicit, or none. The mode none needs AllowInsecure.
	TLS string
	// Username is empty for no authentication.
	Username string
	// Password is the password of the user. The service reads it from the secrets
	// store.
	Password string
	// HeloName is the name in the EHLO command.
	HeloName string
	// CAFile is a file with the root certificates, in PEM form. It is empty for
	// the roots of the system.
	CAFile string
	// Timeout is the time limit of one send. It defaults to 30 seconds.
	Timeout time.Duration
	// MaxMessageBytes is the largest message. It defaults to 10 MiB.
	MaxMessageBytes int
	// AllowInsecure permits TLS mode none.
	AllowInsecure bool
}

// Sender sends messages with an SMTP server. It makes one connection for each
// send.
type Sender struct {
	cfg       Config
	tlsConfig *tls.Config
	auth      smtp.Auth
}

var _ mailsender.Sender = (*Sender)(nil)

// Problem is one wrong value of the config. Field is the name of the field of
// the environment variable, for example HOST.
type Problem struct {
	Field string
	Rule  string
}

// Problems checks the config and returns each wrong value. A zero timeout and a
// zero size are the defaults.
func (c Config) Problems() []Problem {
	if c.Timeout == 0 {
		c.Timeout = DefaultTimeout
	}
	if c.MaxMessageBytes == 0 {
		c.MaxMessageBytes = 10 << 20
	}
	var out []Problem
	add := func(field, rule string) { out = append(out, Problem{Field: field, Rule: rule}) }
	if c.Host == "" {
		add("HOST", "is required")
	}
	if c.Port < 1 || c.Port > 65535 {
		add("PORT", "must be from 1 to 65535")
	}
	if c.Timeout < MinTimeout || c.Timeout > MaxTimeout {
		add("TIMEOUT", fmt.Sprintf("must be from %s to %s", MinTimeout, MaxTimeout))
	}
	if c.MaxMessageBytes < MinMaxMessageBytes || c.MaxMessageBytes > MaxMaxMessageBytes {
		add("MAX_MESSAGE_BYTES", fmt.Sprintf("must be from %d to %d", MinMaxMessageBytes, MaxMaxMessageBytes))
	}
	switch c.TLS {
	case TLSStartTLS, TLSImplicit:
	case TLSNone:
		if !c.AllowInsecure {
			add("ALLOW_INSECURE", "must be true when TLS is none")
		}
		if c.Username != "" {
			add("USERNAME", "needs TLS, so it must be empty when TLS is none")
		}
	default:
		add("TLS", fmt.Sprintf("must be %s, %s, or %s", TLSStartTLS, TLSImplicit, TLSNone))
	}
	return out
}

// New checks the config and makes the sender. It does not connect.
func New(cfg Config) (*Sender, error) {
	if ps := cfg.Problems(); len(ps) > 0 {
		errs := make([]error, 0, len(ps))
		for _, p := range ps {
			errs = append(errs, fmt.Errorf("smtp: %s %s", p.Field, p.Rule))
		}
		return nil, errors.Join(errs...)
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.MaxMessageBytes == 0 {
		cfg.MaxMessageBytes = 10 << 20
	}
	if cfg.HeloName == "" {
		if h, err := os.Hostname(); err == nil && h != "" {
			cfg.HeloName = h
		} else {
			cfg.HeloName = "localhost"
		}
	}
	s := &Sender{cfg: cfg}
	if cfg.TLS != TLSNone {
		tc := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: cfg.Host}
		if cfg.CAFile != "" {
			pem, err := os.ReadFile(cfg.CAFile)
			if err != nil {
				return nil, fmt.Errorf("smtp: read the CA file: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, errors.New("smtp: the CA file has no certificate")
			}
			tc.RootCAs = pool
		}
		s.tlsConfig = tc
	}
	if cfg.Username != "" {
		s.auth = &plainAuth{username: cfg.Username, password: cfg.Password}
	}
	return s, nil
}

// plainAuth is the PLAIN mechanism. The sender uses it only on a TLS
// connection, so it does not need the check of the standard library for the
// connection.
type plainAuth struct{ username, password string }

func (a *plainAuth) Start(*smtp.ServerInfo) (string, []byte, error) {
	return "PLAIN", []byte("\x00" + a.username + "\x00" + a.password), nil
}

func (a *plainAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("unexpected server challenge")
	}
	return nil, nil
}

// Capabilities returns the limits of the adapter. SMTP has no delivery
// notification.
func (s *Sender) Capabilities() mailsender.Capabilities {
	return mailsender.Capabilities{
		DeliveryNotifications: false,
		MaxRecipients:         domain.MaxRecipients,
		MaxMessageBytes:       s.cfg.MaxMessageBytes,
	}
}

// enhancedCode finds the enhanced status code (RFC 3463) at the start of a reply
// text.
var enhancedCode = regexp.MustCompile(`^([245])\.(\d{1,3})\.(\d{1,3})(?:\s|$)`)

// mailboxGone tells whether the enhanced code at the start of text is one of
// 5.1.1, 5.1.2, 5.1.3, 5.1.6, and 5.1.10: the mailbox or the domain does not
// exist or has moved (decision D14).
func mailboxGone(text string) bool {
	m := enhancedCode.FindStringSubmatch(text)
	if m == nil || m[1] != "5" || m[2] != "1" {
		return false
	}
	switch m[3] {
	case "1", "2", "3", "6", "10":
		return true
	}
	return false
}

func sendErr(kind domain.SendFailureKind, reason string) error {
	return &domain.SendError{Kind: kind, Reason: reason}
}

// mapError maps an error of the connection or of a reply to a send error. It
// keeps no text of the error. A reply with a code gives the kind from the
// code and the stage.
func mapError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var te *textproto.Error
	if errors.As(err, &te) {
		switch {
		case te.Code == 530 || te.Code == 534 || te.Code == 535 || te.Code == 538:
			return sendErr(domain.FailureProviderUnavailable, domain.ReasonAuthFailed)
		case te.Code >= 400 && te.Code < 500:
			return sendErr(domain.FailureTransient, domain.ReasonTemporary)
		case te.Code >= 500:
			return sendErr(domain.FailurePermanent, domain.ReasonMessageRejected)
		}
		return sendErr(domain.FailureTransient, domain.ReasonTemporary)
	}
	if isTLSError(err) {
		return sendErr(domain.FailureProviderUnavailable, domain.ReasonTLSFailed)
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return sendErr(domain.FailureTransient, domain.ReasonTimeout)
	}
	return sendErr(domain.FailureTransient, domain.ReasonConnectionFailed)
}

func isTLSError(err error) bool {
	var (
		verify  *tls.CertificateVerificationError
		unknown x509.UnknownAuthorityError
		host    x509.HostnameError
		invalid x509.CertificateInvalidError
		record  tls.RecordHeaderError
		alert   *tls.AlertError
	)
	return errors.As(err, &verify) || errors.As(err, &unknown) || errors.As(err, &host) ||
		errors.As(err, &invalid) || errors.As(err, &record) || errors.As(err, &alert)
}

// Send sends the message with one connection. It gives the message to the
// server for each recipient that the server accepts. A recipient that the server
// rejects is in the result. If the server rejects all recipients, the adapter
// sends no DATA.
func (s *Sender) Send(ctx context.Context, msg mailsender.OutboundMessage) (domain.SendResult, error) {
	if err := ctx.Err(); err != nil {
		return domain.SendResult{}, err
	}
	if len(msg.Raw) > s.cfg.MaxMessageBytes {
		return domain.SendResult{}, sendErr(domain.FailurePermanent, domain.ReasonMessageTooLarge)
	}
	if len(msg.Recipients) == 0 {
		return domain.SendResult{}, sendErr(domain.FailurePermanent, domain.ReasonMessageRejected)
	}
	deadline := time.Now().Add(s.cfg.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	conn, err := s.dial(ctx, deadline)
	if err != nil {
		return domain.SendResult{}, mapError(ctx, err)
	}
	defer func() { _ = conn.Close() }()
	// A cancel of the context closes the connection, so that a blocked read or
	// write ends.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := conn.SetDeadline(deadline); err != nil {
		return domain.SendResult{}, mapError(ctx, err)
	}

	c, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		return domain.SendResult{}, mapError(ctx, err)
	}
	// Quit is a courtesy. Its error does not change the result.
	defer func() { _ = c.Quit() }()
	if err := c.Hello(s.cfg.HeloName); err != nil {
		return domain.SendResult{}, mapError(ctx, err)
	}
	if s.cfg.TLS == TLSStartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return domain.SendResult{}, sendErr(domain.FailureProviderUnavailable, domain.ReasonTLSFailed)
		}
		if err := c.StartTLS(s.tlsConfig); err != nil {
			return domain.SendResult{}, mapError(ctx, err)
		}
	}
	if s.auth != nil {
		if err := c.Auth(s.auth); err != nil {
			if ctx.Err() != nil {
				return domain.SendResult{}, ctx.Err()
			}
			// A 5xx reply to AUTH is a problem of the configuration or of the
			// account. A 4xx reply, a TLS error, a reset, a timeout, and an end of
			// file keep the mapping of mapError.
			var te *textproto.Error
			if errors.As(err, &te) && te.Code >= 500 {
				return domain.SendResult{}, sendErr(domain.FailureProviderUnavailable, domain.ReasonAuthFailed)
			}
			return domain.SendResult{}, mapError(ctx, err)
		}
	}
	if ok, param := c.Extension("SIZE"); ok {
		if limit, err := strconv.Atoi(strings.TrimSpace(param)); err == nil && limit > 0 && limit < len(msg.Raw) {
			return domain.SendResult{}, sendErr(domain.FailurePermanent, domain.ReasonMessageTooLarge)
		}
	}
	if err := c.Mail(string(msg.From)); err != nil {
		return domain.SendResult{}, mapError(ctx, err)
	}
	res := domain.SendResult{Ref: domain.ProviderRef{Provider: Provider}}
	accepted := 0
	for _, to := range msg.Recipients {
		if err := c.Rcpt(string(to)); err != nil {
			rej, mapped := mapRecipientError(ctx, err, to)
			if mapped != nil {
				return domain.SendResult{}, mapped
			}
			res.Rejected = append(res.Rejected, rej)
			continue
		}
		accepted++
	}
	res.MessageIDHeader = domain.HeaderMessageID(msg.Raw)
	res.Ref.ID = res.MessageIDHeader
	if accepted == 0 {
		return res, nil
	}
	w, err := c.Data()
	if err != nil {
		return domain.SendResult{}, mapError(ctx, err)
	}
	if _, err := w.Write(msg.Raw); err != nil {
		return domain.SendResult{}, mapError(ctx, err)
	}
	if err := w.Close(); err != nil {
		return domain.SendResult{}, mapError(ctx, err)
	}
	return res, nil
}

// serverPolicy tells whether a 5xx reply is about the server or the account and
// not about the recipient. These are the codes 530, 534, 535, and 538, and the
// enhanced status codes 5.7.x (security or policy, for example 554 5.7.1 relay
// denied).
func serverPolicy(te *textproto.Error) bool {
	switch te.Code {
	case 530, 534, 535, 538:
		return true
	}
	m := enhancedCode.FindStringSubmatch(te.Msg)
	return m != nil && m[1] == "5" && m[2] == "7"
}

func mapServerPolicy(te *textproto.Error) error {
	switch te.Code {
	case 530, 534, 535, 538:
		return sendErr(domain.FailureProviderUnavailable, domain.ReasonAuthFailed)
	}
	return sendErr(domain.FailureProviderUnavailable, domain.ReasonPolicyRefused)
}

// mapRecipientError maps the error of RCPT. A reply of the server gives a
// rejection. Another error is a failure of the send.
func mapRecipientError(ctx context.Context, err error, to domain.Address) (domain.RecipientRejection, error) {
	var te *textproto.Error
	if ctx.Err() == nil && errors.As(err, &te) {
		switch {
		case te.Code >= 400 && te.Code < 500:
			return domain.RecipientRejection{Address: to, Kind: domain.RejectionTransient}, nil
		case te.Code >= 500 && serverPolicy(te):
			// A refusal of the relay or of the account is a problem of the
			// server, not of the recipient. The send fails, and the worker
			// tries again.
			return domain.RecipientRejection{}, mapServerPolicy(te)
		case te.Code >= 500 && mailboxGone(te.Msg):
			return domain.RecipientRejection{Address: to, Kind: domain.RejectionMailboxGone}, nil
		case te.Code >= 500:
			return domain.RecipientRejection{Address: to, Kind: domain.RejectionPermanent}, nil
		}
	}
	return domain.RecipientRejection{}, mapError(ctx, err)
}

func (s *Sender) dial(ctx context.Context, deadline time.Time) (net.Conn, error) {
	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
	d := net.Dialer{Deadline: deadline}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if s.cfg.TLS != TLSImplicit {
		return conn, nil
	}
	if err := conn.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		return nil, err
	}
	tc := tls.Client(conn, s.tlsConfig)
	if err := tc.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return tc, nil
}
