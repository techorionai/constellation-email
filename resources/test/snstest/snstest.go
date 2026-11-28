// Package snstest is a test SNS publisher. It makes a test CA and a certificate
// for the SNS host name, serves the signing certificates on a TLS test server, and
// signs SNS messages with SHA256 as SNS does (decision D15). The decoder of
// internal/adapters/sns gets the test CA and a dial function through
// sns.WithTestTrust (decision D8), so the check code of the decoder runs
// with no change. Only test code imports this package.
package snstest

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"context"

	"github.com/techorionai/constellation-email/internal/adapters/sns"
)

// Host is the SNS host name of the test region.
const Host = "sns.us-east-1.amazonaws.com"

// Region is the region of the test host.
const Region = "us-east-1"

// TopicARN is a topic that the tests use.
const TopicARN = "arn:aws:sns:us-east-1:123456789012:email-notifications"

// Server is the TLS test server and the signer.
type Server struct {
	t     testing.TB
	roots *x509.CertPool
	ca    *ca
	srv   *httptest.Server

	mu              sync.Mutex
	certs           map[string]*served
	requests        []string
	confirmRedirect bool
	confirmSlow     bool
	// Default is a valid certificate.
	Default *Cert
	seq     int
}

type ca struct {
	cert *x509.Certificate
	key  *rsa.PrivateKey
}

type served struct {
	pem         []byte
	redirect    bool
	slow        bool
	serverError bool
}

// Cert is a signing certificate that the server serves.
type Cert struct {
	// URL is the SigningCertURL.
	URL string
	key *rsa.PrivateKey
	s   *Server
}

// CertSpec changes a certificate.
type CertSpec struct {
	// Expired makes a certificate that is not valid now.
	Expired bool
	// OtherCA makes a certificate of a CA that is not in the roots.
	OtherCA bool
	// Big makes a response of more than 16 KiB.
	Big bool
	// Redirect makes the server answer with a redirect.
	Redirect bool
	// Slow makes the server give no answer for 20 seconds.
	Slow bool
	// ServerError makes the server answer with status 503, a failure that can pass.
	ServerError bool
}

func newCA(t testing.TB, name string) *ca {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("snstest: %v", err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("snstest: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("snstest: %v", err)
	}
	return &ca{cert: cert, key: key}
}

// issue makes a leaf certificate. The signing key is in the result.
func (c *ca) issue(t testing.TB, names []string, expired bool) ([]byte, *rsa.PrivateKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("snstest: %v", err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "test"}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(12 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if expired {
		tpl.NotBefore, tpl.NotAfter = time.Now().Add(-48*time.Hour), time.Now().Add(-24*time.Hour)
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, c.cert, &key.PublicKey, c.key)
	if err != nil {
		t.Fatalf("snstest: %v", err)
	}
	return der, key
}

// New starts the test server. The cleanup of t stops it.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{t: t, ca: newCA(t, "snstest root"), roots: x509.NewCertPool(), certs: map[string]*served{}}
	s.roots.AddCert(s.ca.cert)
	der, key := s.ca.issue(t, []string{Host, "sns.eu-west-1.amazonaws.com", "sns.us-west-2.amazonaws.com"}, false)
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.handle))
	s.srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	s.srv.StartTLS()
	t.Cleanup(s.srv.Close)
	s.Default = s.NewCert(CertSpec{})
	return s
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r.URL.RequestURI())
	cert := s.certs[r.URL.Path]
	redirect, slow := s.confirmRedirect, s.confirmSlow
	s.mu.Unlock()
	if cert == nil {
		if r.URL.Path == "/" {
			switch {
			case redirect:
				http.Redirect(w, r, "https://"+Host+"/other", http.StatusFound)
			case slow:
				select {
				case <-time.After(20 * time.Second):
				case <-r.Context().Done():
				}
			default:
				w.WriteHeader(http.StatusOK)
			}
			return
		}
		http.NotFound(w, r)
		return
	}
	switch {
	case cert.serverError:
		w.WriteHeader(http.StatusServiceUnavailable)
	case cert.redirect:
		http.Redirect(w, r, "https://"+Host+"/SimpleNotificationService-00000000000000000000000000000000.pem", http.StatusFound)
	case cert.slow:
		select {
		case <-time.After(20 * time.Second):
		case <-r.Context().Done():
		}
	default:
		_, _ = w.Write(cert.pem)
	}
}

// SetConfirmRedirect makes a GET of a subscribe URL answer with a redirect.
func (s *Server) SetConfirmRedirect(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.confirmRedirect = v
}

// SetConfirmSlow makes a GET of a subscribe URL give no answer for 20 seconds.
func (s *Server) SetConfirmSlow(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.confirmSlow = v
}

// Options returns the options that give the test trust to a decoder.
func (s *Server) Options() []sns.Option {
	addr := s.srv.Listener.Addr().String()
	return []sns.Option{sns.WithTestTrust(s.roots, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	})}
}

// Requests returns the request URIs that the server received, in order.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

// CountRequests returns the number of requests with a URI that starts with the
// prefix.
func (s *Server) CountRequests(prefix string) int {
	n := 0
	for _, r := range s.Requests() {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

// ResetRequests forgets the requests.
func (s *Server) ResetRequests() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = nil
}

func (s *Server) nextPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	return fmt.Sprintf("/SimpleNotificationService-%032x.pem", s.seq)
}

// NewCert makes a signing certificate and serves it at a new URL.
func (s *Server) NewCert(spec CertSpec) *Cert {
	s.t.Helper()
	issuer := s.ca
	if spec.OtherCA {
		issuer = newCA(s.t, "snstest other root")
	}
	der, key := issuer.issue(s.t, nil, spec.Expired)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if spec.Big {
		pemBytes = append(pemBytes, bytes.Repeat([]byte("# padding\n"), 1800)...)
	}
	path := s.nextPath()
	s.mu.Lock()
	s.certs[path] = &served{pem: pemBytes, redirect: spec.Redirect, slow: spec.Slow, serverError: spec.ServerError}
	s.mu.Unlock()
	return &Cert{URL: "https://" + Host + path, key: key, s: s}
}

// Alias serves the same certificate at a new URL.
func (c *Cert) Alias() *Cert {
	c.s.mu.Lock()
	var src *served
	for p, v := range c.s.certs {
		if strings.HasSuffix(c.URL, p) {
			src = v
		}
	}
	c.s.mu.Unlock()
	path := c.s.nextPath()
	c.s.mu.Lock()
	c.s.certs[path] = src
	c.s.mu.Unlock()
	return &Cert{URL: "https://" + Host + path, key: c.key, s: c.s}
}

// Message is an SNS message that the signer signs.
type Message struct {
	Type      string
	MessageID string
	TopicARN  string
	// Subject is nil for a message with no subject.
	Subject      *string
	Message      string
	Timestamp    time.Time
	SubscribeURL string
	Token        string
	// SignatureVersion defaults to 2. The signature uses SHA256 for 2 and SHA1
	// is not supported, so the test signs version 1 messages with SHA256 too.
	SignatureVersion string
	// CertURL overrides the URL of the signing certificate.
	CertURL string
}

// Notification returns a message of the type Notification for a payload.
func Notification(id, payload string, ts time.Time) Message {
	return Message{Type: "Notification", MessageID: id, TopicARN: TopicARN, Message: payload, Timestamp: ts}
}

// Subscription returns a message of the type SubscriptionConfirmation.
func Subscription(id, subscribeURL string, ts time.Time) Message {
	return Message{
		Type: "SubscriptionConfirmation", MessageID: id, TopicARN: TopicARN, Message: "You have chosen to subscribe.",
		Timestamp: ts, SubscribeURL: subscribeURL, Token: "token-1",
	}
}

// ConfirmURL returns a valid SubscribeURL of the test topic.
func ConfirmURL() string {
	return "https://" + Host + "/?Action=ConfirmSubscription&TopicArn=" + TopicARN + "&Token=token-1"
}

// StringToSign returns the string that SNS signs for the message. It follows the
// documentation of AWS and does not use the code of the decoder.
func StringToSign(m Message) string {
	var b strings.Builder
	add := func(k, v string) { b.WriteString(k + "\n" + v + "\n") }
	ts := m.Timestamp.UTC().Format("2006-01-02T15:04:05.000Z")
	switch m.Type {
	case "Notification":
		add("Message", m.Message)
		add("MessageId", m.MessageID)
		if m.Subject != nil {
			add("Subject", *m.Subject)
		}
		add("Timestamp", ts)
		add("TopicArn", m.TopicARN)
		add("Type", m.Type)
	default:
		add("Message", m.Message)
		add("MessageId", m.MessageID)
		add("SubscribeURL", m.SubscribeURL)
		add("Timestamp", ts)
		add("Token", m.Token)
		add("TopicArn", m.TopicARN)
		add("Type", m.Type)
	}
	return b.String()
}

// Sign signs the message with the certificate and returns the JSON body.
func (c *Cert) Sign(m Message) []byte {
	c.s.t.Helper()
	sum := sha256.Sum256([]byte(StringToSign(m)))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, sum[:])
	if err != nil {
		c.s.t.Fatalf("snstest: %v", err)
	}
	version := m.SignatureVersion
	if version == "" {
		version = "2"
	}
	certURL := m.CertURL
	if certURL == "" {
		certURL = c.URL
	}
	obj := map[string]any{
		"Type": m.Type, "MessageId": m.MessageID, "TopicArn": m.TopicARN, "Message": m.Message,
		"Timestamp": m.Timestamp.UTC().Format("2006-01-02T15:04:05.000Z"), "SignatureVersion": version,
		"Signature": base64.StdEncoding.EncodeToString(sig), "SigningCertURL": certURL,
		"UnsubscribeURL": "https://" + Host + "/?Action=Unsubscribe",
	}
	if m.Subject != nil {
		obj["Subject"] = *m.Subject
	}
	if m.SubscribeURL != "" {
		obj["SubscribeURL"] = m.SubscribeURL
		obj["Token"] = m.Token
	}
	body, err := json.Marshal(obj)
	if err != nil {
		c.s.t.Fatalf("snstest: %v", err)
	}
	return body
}
