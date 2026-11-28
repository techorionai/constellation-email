package testserver

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

// MiniStackImage is the AWS emulator of the SES tests. The tag is exact (decision
// D14). MiniStack has MIT license and needs no account. The SES API v2 operation
// SendEmail with raw content works with this tag (the spike of decision D14).
const MiniStackImage = "ministackorg/ministack:1.5.45"

// SESIdentityDomain is the domain that the emulator accepts as a verified sender
// and recipient domain. The tests use addresses of this domain.
const SESIdentityDomain = "example.test"

// MiniStack is a MiniStack container. It sends each message that it accepts to
// the SMTP server of a Mailpit container (the relay of the emulator). The tests
// read the sent messages from Mailpit, as the provider received them.
type MiniStack struct {
	Container testcontainers.Container
	// Addr is the host and the port of the emulator for the test process.
	Addr string
	// Mailpit receives the relayed messages.
	Mailpit *Mailpit

	// own is true if the emulator made its network and its Mailpit container.
	own bool
	net *testcontainers.DockerNetwork
}

// Endpoint returns the URL of the emulator for the SES SDK.
func (m *MiniStack) Endpoint() string { return "http://" + m.Addr }

// StartMiniStack starts a network, a Mailpit container, and a MiniStack container
// that relays to the Mailpit container. The cleanup of t stops them.
func StartMiniStack(ctx context.Context, t testing.TB) *MiniStack {
	t.Helper()
	m, err := NewStandaloneMiniStack(ctx)
	if err != nil {
		t.Fatalf("testserver: %v", err)
	}
	t.Cleanup(m.Close)
	return m
}

// NewStandaloneMiniStack is StartMiniStack with an error result. Close stops the
// network and the 2 containers. It is for TestMain.
func NewStandaloneMiniStack(ctx context.Context) (*MiniStack, error) {
	nw, err := network.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("network: %w", err)
	}
	mp, err := NewMailpit(ctx, MailpitOptions{AllowedRecipients: MailpitAllowedRecipients, Network: nw.Name})
	if err != nil {
		_ = nw.Remove(context.Background())
		return nil, err
	}
	m, err := NewMiniStack(ctx, nw.Name, mp)
	if err != nil {
		mp.Close()
		_ = nw.Remove(context.Background())
		return nil, err
	}
	m.own, m.net = true, nw
	return m, nil
}

// NewMiniStack starts a MiniStack container in a network that has a Mailpit
// container with the alias mailpit. It makes the verified identity of the test
// domain. Call Close to stop it.
func NewMiniStack(ctx context.Context, networkName string, mp *Mailpit) (*MiniStack, error) {
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:          MiniStackImage,
			ExposedPorts:   []string{"4566/tcp"},
			Env:            map[string]string{"SMTP_HOST": "mailpit:1025"},
			Networks:       []string{networkName},
			NetworkAliases: map[string][]string{networkName: {"ministack"}},
			WaitingFor:     wait.ForHTTP("/_ministack/health").WithPort("4566/tcp").WithStartupTimeout(2 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		return nil, fmt.Errorf("start ministack: %w", err)
	}
	m := &MiniStack{Container: c, Mailpit: mp}
	host, err := c.Host(ctx)
	if err != nil {
		m.Close()
		return nil, err
	}
	port, err := c.MappedPort(ctx, "4566/tcp")
	if err != nil {
		m.Close()
		return nil, err
	}
	m.Addr = net.JoinHostPort(host, port.Port())
	if err := m.verifyIdentity(ctx); err != nil {
		m.Close()
		return nil, err
	}
	return m, nil
}

// verifyIdentity makes the identity of the test domain with the SES API v2. The
// emulator does not check the signature of a request.
func (m *MiniStack) verifyIdentity(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Endpoint()+"/v2/email/identities",
		bytes.NewReader([]byte(`{"EmailIdentity":"`+SESIdentityDomain+`"}`)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=test/20260101/us-east-1/ses/aws4_request, SignedHeaders=host, Signature=x")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("make the SES identity: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("make the SES identity: status %d: %s", resp.StatusCode, body)
	}
	return nil
}

// Close stops the container.
func (m *MiniStack) Close() {
	if m == nil {
		return
	}
	if m.Container != nil {
		_ = testcontainers.TerminateContainer(m.Container)
	}
	if m.own {
		m.Mailpit.Close()
		if m.net != nil {
			_ = m.net.Remove(context.Background())
		}
	}
}
