package testserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/techorionai/constellation-email/internal/ports/mailsender/sendertest"
)

// MailpitImage is the SMTP test server of the provider tests. The tag is exact.
// The Compose install of constellation-deploy uses the same tag.
const MailpitImage = "axllent/mailpit:v1.34.0"

// MailpitAllowedRecipients is the expression that the default Mailpit gives to
// --smtp-allowed-recipients. Mailpit rejects each other recipient with the reply
// 550 5.1.0. Tests use the domain example.test for a recipient that Mailpit
// accepts, and another domain, for example blocked.test, for a recipient that it
// rejects.
const MailpitAllowedRecipients = `^[^@]+@example\.test$`

// Mailpit is a Mailpit container.
type Mailpit struct {
	Container testcontainers.Container
	// SMTPAddr is the host and the port of the SMTP server, for the test process.
	SMTPAddr string
	// APIURL is the URL of the REST API.
	APIURL string
}

// MailpitOptions change a Mailpit container.
type MailpitOptions struct {
	// AllowedRecipients is the value of --smtp-allowed-recipients. An empty
	// value accepts each recipient.
	AllowedRecipients string
	// CertPEM and KeyPEM turn on STARTTLS. AuthLine is a line "user:password"
	// of the auth file. The auth needs the certificate.
	CertPEM, KeyPEM []byte
	AuthLine        string
	// Network is the name of a container network. The container joins it with
	// the alias mailpit. An empty value means no network.
	Network string
}

// StartMailpit starts a Mailpit container. The cleanup of t stops it.
func StartMailpit(ctx context.Context, t testing.TB, o MailpitOptions) *Mailpit {
	t.Helper()
	m, err := NewMailpit(ctx, o)
	if err != nil {
		t.Fatalf("testserver: %v", err)
	}
	t.Cleanup(m.Close)
	return m
}

// NewMailpit starts a Mailpit container. Call Close to stop it.
func NewMailpit(ctx context.Context, o MailpitOptions) (*Mailpit, error) {
	env := map[string]string{}
	if o.AllowedRecipients != "" {
		env["MP_SMTP_ALLOWED_RECIPIENTS"] = o.AllowedRecipients
	}
	var files []testcontainers.ContainerFile
	if len(o.CertPEM) > 0 {
		env["MP_SMTP_TLS_CERT"], env["MP_SMTP_TLS_KEY"] = "/certs/cert.pem", "/certs/key.pem"
		files = append(files,
			testcontainers.ContainerFile{Reader: bytes.NewReader(o.CertPEM), ContainerFilePath: "/certs/cert.pem", FileMode: 0o644},
			testcontainers.ContainerFile{Reader: bytes.NewReader(o.KeyPEM), ContainerFilePath: "/certs/key.pem", FileMode: 0o644})
	}
	if o.AuthLine != "" {
		env["MP_SMTP_AUTH_FILE"] = "/certs/auth.txt"
		files = append(files, testcontainers.ContainerFile{Reader: strings.NewReader(o.AuthLine + "\n"), ContainerFilePath: "/certs/auth.txt", FileMode: 0o644})
	}
	req := testcontainers.ContainerRequest{
		Image: MailpitImage, ExposedPorts: []string{"1025/tcp", "8025/tcp"}, Env: env, Files: files,
		WaitingFor: wait.ForHTTP("/livez").WithPort("8025/tcp").WithStartupTimeout(2 * time.Minute),
	}
	if o.Network != "" {
		req.Networks = []string{o.Network}
		req.NetworkAliases = map[string][]string{o.Network: {"mailpit"}}
	}
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{ContainerRequest: req, Started: true})
	if err != nil {
		return nil, fmt.Errorf("start mailpit: %w", err)
	}
	m := &Mailpit{Container: c}
	host, err := c.Host(ctx)
	if err != nil {
		m.Close()
		return nil, err
	}
	smtpPort, err := c.MappedPort(ctx, "1025/tcp")
	if err != nil {
		m.Close()
		return nil, err
	}
	apiPort, err := c.MappedPort(ctx, "8025/tcp")
	if err != nil {
		m.Close()
		return nil, err
	}
	m.SMTPAddr = net.JoinHostPort(host, smtpPort.Port())
	m.APIURL = "http://" + net.JoinHostPort(host, apiPort.Port())
	return m, nil
}

// Close stops the container.
func (m *Mailpit) Close() {
	if m != nil && m.Container != nil {
		_ = testcontainers.TerminateContainer(m.Container)
	}
}

// SMTPHostPort returns the host and the port of the SMTP server.
func (m *Mailpit) SMTPHostPort() (string, int) {
	host, port, _ := net.SplitHostPort(m.SMTPAddr)
	var n int
	_, _ = fmt.Sscanf(port, "%d", &n)
	return host, n
}

type mailpitAddress struct {
	Address string `json:"Address"`
}

type mailpitMessage struct {
	ID         string           `json:"ID"`
	ReturnPath string           `json:"ReturnPath"`
	To         []mailpitAddress `json:"To"`
	Cc         []mailpitAddress `json:"Cc"`
	Bcc        []mailpitAddress `json:"Bcc"`
	Subject    string           `json:"Subject"`
}

func (m *Mailpit) get(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.APIURL+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mailpit %s: status %d", path, resp.StatusCode)
	}
	return body, nil
}

// Received returns the messages that Mailpit has, with the envelope and the raw
// message. It is the Received function of the contract suite harness.
func (m *Mailpit) Received(ctx context.Context) ([]sendertest.Received, error) {
	body, err := m.get(ctx, "/api/v1/messages?limit=500")
	if err != nil {
		return nil, err
	}
	var list struct {
		Messages []mailpitMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}
	out := make([]sendertest.Received, 0, len(list.Messages))
	for _, s := range list.Messages {
		detail, err := m.get(ctx, "/api/v1/message/"+s.ID)
		if err != nil {
			return nil, err
		}
		var d mailpitMessage
		if err := json.Unmarshal(detail, &d); err != nil {
			return nil, err
		}
		raw, err := m.get(ctx, "/api/v1/message/"+s.ID+"/raw")
		if err != nil {
			return nil, err
		}
		r := sendertest.Received{EnvelopeFrom: d.ReturnPath, Raw: stripBccHeader(raw)}
		for _, list := range [][]mailpitAddress{d.To, d.Cc, d.Bcc} {
			for _, a := range list {
				r.EnvelopeTo = append(r.EnvelopeTo, a.Address)
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// MessagesWithSubject returns the received messages with the subject.
func (m *Mailpit) MessagesWithSubject(ctx context.Context, subject string) ([]sendertest.Received, error) {
	all, err := m.Received(ctx)
	if err != nil {
		return nil, err
	}
	var out []sendertest.Received
	for _, r := range all {
		if subjectOf(r.Raw) == subject {
			out = append(out, r)
		}
	}
	return out, nil
}

// subjectOf reads the Subject header of a raw message. It does not decode the
// text. Tests use ASCII subjects.
func subjectOf(raw []byte) string {
	for _, line := range strings.Split(string(raw), "\r\n") {
		if line == "" {
			return ""
		}
		if v, ok := strings.CutPrefix(line, "Subject: "); ok {
			return v
		}
	}
	return ""
}

// WaitForSubject waits until Mailpit has n messages with the subject, and
// returns them.
func (m *Mailpit) WaitForSubject(t testing.TB, subject string, n int, limit time.Duration) []sendertest.Received {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		got, err := m.MessagesWithSubject(ctx, subject)
		cancel()
		if err == nil && len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("testserver: mailpit has %d messages with the subject %q after %s, want %d (error: %v)", len(got), subject, limit, n, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// stripBccHeader removes the header Bcc from the header block of a raw message.
// Mailpit adds this header to a message that has recipients in the envelope only.
// The message that the service sends has no such header (test U1 of the domain).
// The harness gets the message as the provider received it, so it removes the
// header that Mailpit added.
func stripBccHeader(raw []byte) []byte {
	head, body, found := bytes.Cut(raw, []byte("\r\n\r\n"))
	if !found {
		return raw
	}
	var out [][]byte
	skip := false
	for _, line := range bytes.Split(head, []byte("\r\n")) {
		switch {
		case len(line) > 0 && (line[0] == ' ' || line[0] == '\t'):
			if skip {
				continue
			}
		case bytes.HasPrefix(bytes.ToLower(line), []byte("bcc:")):
			skip = true
			continue
		default:
			skip = false
		}
		out = append(out, line)
	}
	return append(append(bytes.Join(out, []byte("\r\n")), []byte("\r\n\r\n")...), body...)
}
