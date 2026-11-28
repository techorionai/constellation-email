// Package sns checks the authenticity of an AWS SNS message and gives the payload
// to a providernotices.PayloadDecoder. It implements providernotices.Decoder.
// The checks follow the AWS rules for the signature of an SNS message and the
// OWASP guidance for webhooks and SSRF (decisions D6 and D7). The package makes a
// request to the network in two cases only: the download of the signing
// certificate and the confirmation of a subscription. Each request goes to an
// SNS host that the checks accept. No text of a message, no signature, and no
// certificate leaves the package (decision D17).
package sns

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/techorionai/constellation-email/internal/ports/providernotices"
)

// Limits of the checks.
const (
	// MaxBodyBytes is the largest body of an SNS message.
	MaxBodyBytes = 512 << 10
	// MaxFutureSkew is the time that a timestamp can be in the future.
	MaxFutureSkew = 5 * time.Minute
	// MinMaxAge and MaxMaxAge are the limits of the config value MaxAge.
	MinMaxAge = 5 * time.Minute
	MaxMaxAge = 24 * time.Hour
	// MaxTopics is the largest number of topic ARNs of the config.
	MaxTopics = 10

	networkTimeout = 5 * time.Second
	maxCertBytes   = 16 << 10
	maxConfirmRead = 16 << 10
	maxCertEntries = 32
	certTTL        = 24 * time.Hour
)

var (
	hostPattern = regexp.MustCompile(`^sns\.([a-z0-9-]+)\.amazonaws\.com(\.cn)?$`)
	certPath    = regexp.MustCompile(`^/SimpleNotificationService-[0-9a-f]{32}\.pem$`)
)

// Config is the config of the decoder.
type Config struct {
	// TopicARNs are the topics that the service accepts.
	TopicARNs []string
	// MaxAge is the largest age of a message.
	MaxAge time.Duration
}

// Problems checks the config and returns one text for each wrong value. The
// text starts with the field name.
func (c Config) Problems() []string {
	var out []string
	if len(c.TopicARNs) < 1 || len(c.TopicARNs) > MaxTopics {
		out = append(out, fmt.Sprintf("TOPIC_ARNS: must have 1 to %d topic ARNs", MaxTopics))
	}
	for _, a := range c.TopicARNs {
		if _, ok := arnRegion(a); !ok {
			out = append(out, "TOPIC_ARNS: each value must be an SNS topic ARN")
			break
		}
	}
	if c.MaxAge < MinMaxAge || c.MaxAge > MaxMaxAge {
		out = append(out, fmt.Sprintf("MAX_AGE: must be from %s to %s", MinMaxAge, MaxMaxAge))
	}
	return out
}

// Option changes a decoder.
type Option func(*Decoder)

// WithClock sets the clock. It is for tests.
func WithClock(now func() time.Time) Option { return func(d *Decoder) { d.now = now } }

// WithLogger sets the logger.
func WithLogger(l *slog.Logger) Option { return func(d *Decoder) { d.log = l } }

// WithTestTrust sets the roots for the check of the certificate chain and of the
// TLS connection, and a function that connects to the test server in place of
// the SNS host. Only test files and resources/test call it (decision D8). The
// import test finds each other caller. No environment variable can set it.
func WithTestTrust(roots *x509.CertPool, dial func(ctx context.Context, network, addr string) (net.Conn, error)) Option {
	return func(d *Decoder) { d.roots, d.dial = roots, dial }
}

// Decoder checks SNS messages.
type Decoder struct {
	cfg     Config
	topics  map[string]bool
	payload providernotices.PayloadDecoder
	now     func() time.Time
	log     *slog.Logger
	roots   *x509.CertPool
	dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	client  *http.Client

	mu       sync.Mutex
	cache    map[string]*certEntry
	inflight map[string]*certCall
}

var _ providernotices.Decoder = (*Decoder)(nil)

type certEntry struct {
	cert    *x509.Certificate
	fetched time.Time
}

type certCall struct {
	done chan struct{}
	cert *x509.Certificate
	err  error
}

// New checks the config and makes a decoder. It does not connect.
func New(cfg Config, payload providernotices.PayloadDecoder, opts ...Option) (*Decoder, error) {
	if ps := cfg.Problems(); len(ps) > 0 {
		errs := make([]error, 0, len(ps))
		for _, p := range ps {
			errs = append(errs, errors.New("sns: "+p))
		}
		return nil, errors.Join(errs...)
	}
	if payload == nil {
		return nil, errors.New("sns: the payload decoder is required")
	}
	d := &Decoder{
		cfg: cfg, payload: payload, now: time.Now, log: slog.Default(), topics: map[string]bool{},
		cache: map[string]*certEntry{}, inflight: map[string]*certCall{},
	}
	for _, a := range cfg.TopicARNs {
		d.topics[a] = true
	}
	for _, o := range opts {
		o(d)
	}
	tr := &http.Transport{
		Proxy:               nil,
		DialContext:         d.dial,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: d.roots},
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: networkTimeout,
	}
	d.client = &http.Client{
		Transport:     tr,
		Timeout:       networkTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return d, nil
}

// envelope has the fields of an SNS message.
type envelope struct {
	Type             string `json:"Type"`
	MessageID        string `json:"MessageId"`
	Token            string `json:"Token"`
	TopicARN         string `json:"TopicArn"`
	Subject          string `json:"Subject"`
	Message          string `json:"Message"`
	SubscribeURL     string `json:"SubscribeURL"`
	Timestamp        string `json:"Timestamp"`
	SignatureVersion string `json:"SignatureVersion"`
	Signature        string `json:"Signature"`
	SigningCertURL   string `json:"SigningCertURL"`
	hasSubject       bool
}

// Decode checks the message in the order of decision D6, and then decodes the
// payload or confirms the subscription.
func (d *Decoder) Decode(ctx context.Context, raw providernotices.Raw) (providernotices.Notification, error) {
	// 1. The body is a JSON object of 512 KiB or less.
	if len(raw.Body) > MaxBodyBytes {
		return providernotices.Notification{}, providernotices.Refused("body_too_large")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw.Body, &obj); err != nil || obj == nil {
		return providernotices.Notification{}, providernotices.Malformed("not_json")
	}
	var env envelope
	if err := json.Unmarshal(raw.Body, &env); err != nil {
		return providernotices.Notification{}, providernotices.Malformed("not_json")
	}
	_, env.hasSubject = obj["Subject"]
	if s, ok := obj["Subject"]; ok && string(s) == "null" {
		env.hasSubject = false
	}
	// 2. The type.
	switch env.Type {
	case "Notification", "SubscriptionConfirmation", "UnsubscribeConfirmation":
	default:
		return providernotices.Notification{}, providernotices.Refused("type")
	}
	// 3. The signature version. Version 1 uses SHA1.
	if env.SignatureVersion != "2" {
		return providernotices.Notification{}, providernotices.Refused("signature_version")
	}
	// 4. The topic.
	if !d.topics[env.TopicARN] {
		return providernotices.Notification{}, providernotices.Refused("topic")
	}
	region, _ := arnRegion(env.TopicARN)
	// 5. The age.
	now := d.now()
	ts, err := time.Parse(time.RFC3339, env.Timestamp)
	if err != nil || now.Sub(ts) > d.cfg.MaxAge || ts.Sub(now) > MaxFutureSkew {
		return providernotices.Notification{}, providernotices.Refused("timestamp")
	}
	// 6. The URL of the certificate.
	certURL, ok := checkSNSURL(env.SigningCertURL, region, certPath)
	if !ok {
		return providernotices.Notification{}, providernotices.Refused("cert_url")
	}
	if env.MessageID == "" {
		return providernotices.Notification{}, providernotices.Refused("message_id")
	}
	// 7. The certificate. 8. The signature.
	cert, err := d.certificate(ctx, certURL)
	if err != nil {
		if ctx.Err() != nil {
			return providernotices.Notification{}, ctx.Err()
		}
		if errors.Is(err, providernotices.ErrUnavailable) {
			// A network failure can pass. SNS sends the notification again for 503.
			return providernotices.Notification{}, err
		}
		return providernotices.Notification{}, providernotices.Refused("cert")
	}
	if !verify(cert, env) {
		return providernotices.Notification{}, providernotices.Refused("signature")
	}
	switch env.Type {
	case "SubscriptionConfirmation":
		return providernotices.Notification{}, d.confirm(ctx, env, region)
	case "UnsubscribeConfirmation":
		d.log.InfoContext(ctx, "an SNS topic sent an unsubscribe confirmation", "topic", env.TopicARN)
		return providernotices.Notification{}, nil
	}
	return d.payload.DecodePayload(ctx, []byte(env.Message), env.MessageID, raw.ReceivedAt)
}

// arnRegion returns the region of an SNS topic ARN.
func arnRegion(arn string) (string, bool) {
	p := strings.Split(arn, ":")
	if len(p) != 6 || !strings.HasPrefix(p[0], "arn") || p[2] != "sns" || p[3] == "" || p[4] == "" || p[5] == "" {
		return "", false
	}
	return p[3], true
}

// checkSNSURL checks the rules of an SNS URL: https, no user info, no port, no
// query for a certificate, no fragment, a host of the SNS pattern with the region
// of the topic, and a path that matches. It returns the URL.
func checkSNSURL(raw, region string, path *regexp.Regexp) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" || u.Opaque != "" || u.RawFragment != "" {
		return nil, false
	}
	m := hostPattern.FindStringSubmatch(u.Host)
	if m == nil || m[1] != region || strings.ContainsAny(raw, "#") {
		return nil, false
	}
	if path != nil && (!path.MatchString(u.EscapedPath()) || u.RawQuery != "" || u.ForceQuery) {
		return nil, false
	}
	return u, true
}

// stringToSign builds the string of the message type (AWS documentation, "Verify
// the signatures of Amazon SNS messages").
func stringToSign(e envelope) string {
	var fields [][2]string
	switch e.Type {
	case "Notification":
		fields = [][2]string{{"Message", e.Message}, {"MessageId", e.MessageID}}
		if e.hasSubject {
			fields = append(fields, [2]string{"Subject", e.Subject})
		}
		fields = append(fields, [2]string{"Timestamp", e.Timestamp}, [2]string{"TopicArn", e.TopicARN}, [2]string{"Type", e.Type})
	default:
		fields = [][2]string{
			{"Message", e.Message}, {"MessageId", e.MessageID}, {"SubscribeURL", e.SubscribeURL}, {"Timestamp", e.Timestamp},
			{"Token", e.Token}, {"TopicArn", e.TopicARN}, {"Type", e.Type},
		}
	}
	var b strings.Builder
	for _, f := range fields {
		b.WriteString(f[0])
		b.WriteByte('\n')
		b.WriteString(f[1])
		b.WriteByte('\n')
	}
	return b.String()
}

// verify checks the SHA256 signature of the message with the certificate.
func verify(cert *x509.Certificate, e envelope) bool {
	sig, err := base64.StdEncoding.DecodeString(e.Signature)
	if err != nil {
		return false
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return false
	}
	sum := sha256.Sum256([]byte(stringToSign(e)))
	return rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) == nil
}

// certificate returns the certificate of the URL from the cache, or downloads it.
// Only one download for each URL runs at the same time.
func (d *Decoder) certificate(ctx context.Context, u *url.URL) (*x509.Certificate, error) {
	key := u.String()
	d.mu.Lock()
	if e, ok := d.cache[key]; ok && d.now().Sub(e.fetched) < certTTL {
		d.mu.Unlock()
		return e.cert, nil
	}
	if c, ok := d.inflight[key]; ok {
		d.mu.Unlock()
		select {
		case <-c.done:
			if c.err != nil {
				return nil, c.err
			}
			return c.cert, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c := &certCall{done: make(chan struct{})}
	d.inflight[key] = c
	d.mu.Unlock()

	c.cert, c.err = d.download(ctx, u)

	d.mu.Lock()
	delete(d.inflight, key)
	if c.err == nil {
		d.store(key, c.cert)
	}
	d.mu.Unlock()
	close(c.done)
	return c.cert, c.err
}

// store keeps a certificate. It keeps at most maxCertEntries entries and
// removes the oldest entry first. The caller has the lock.
func (d *Decoder) store(key string, cert *x509.Certificate) {
	if _, ok := d.cache[key]; !ok && len(d.cache) >= maxCertEntries {
		oldest, at := "", time.Time{}
		for k, e := range d.cache {
			if oldest == "" || e.fetched.Before(at) {
				oldest, at = k, e.fetched
			}
		}
		delete(d.cache, oldest)
	}
	d.cache[key] = &certEntry{cert: cert, fetched: d.now()}
}

// download gets the certificate and checks the chain.
func (d *Decoder) download(ctx context.Context, u *url.URL) (*x509.Certificate, error) {
	ctx, cancel := context.WithTimeout(ctx, networkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.client.Do(req) //nolint:gosec // The URL passed the SNS host and path checks.
	if err != nil {
		return nil, providernotices.Unavailable("cert_download")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 500 {
		return nil, providernotices.Unavailable("cert_download")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("sns: the certificate download gave a status that is not 200")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCertBytes+1))
	if err != nil {
		return nil, providernotices.Unavailable("cert_download")
	}
	if len(data) > maxCertBytes {
		return nil, errors.New("sns: the certificate is too large")
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("sns: the certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, errors.New("sns: the certificate is not valid")
	}
	opts := x509.VerifyOptions{Roots: d.roots, CurrentTime: d.now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}
	if _, err := cert.Verify(opts); err != nil {
		return nil, errors.New("sns: the certificate chain is not valid")
	}
	return cert, nil
}

// confirm sends the confirmation of a subscription (decision D7). The caller
// checked the signature.
func (d *Decoder) confirm(ctx context.Context, e envelope, region string) error {
	u, ok := checkSNSURL(e.SubscribeURL, region, nil)
	if !ok || u.Path != "/" {
		return providernotices.Refused("subscribe_url")
	}
	q := u.Query()
	if q.Get("Action") != "ConfirmSubscription" || q.Get("TopicArn") != e.TopicARN || q.Get("Token") == "" {
		return providernotices.Refused("subscribe_url")
	}
	ctx, cancel := context.WithTimeout(ctx, networkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return errors.New("sns: the confirmation request is not valid")
	}
	resp, err := d.client.Do(req) //nolint:gosec // The URL passed the SNS host, path, and query checks.
	if err != nil {
		return providernotices.Unavailable("confirm")
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxConfirmRead))
	if resp.StatusCode >= 500 {
		return providernotices.Unavailable("confirm")
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return errors.New("sns: the confirmation gave a status that is not 2xx")
	}
	d.log.InfoContext(ctx, "an SNS subscription is confirmed", "topic", e.TopicARN)
	return nil
}

// CachedCertificates returns the number of certificates in the cache. A test
// uses it to check the limit of the cache.
func (d *Decoder) CachedCertificates() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.cache)
}
