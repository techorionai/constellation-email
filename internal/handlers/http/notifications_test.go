package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/clientinfo"
	platformmock "github.com/techorionai/constellation-platform-go/resources/test/mock"

	memadapter "github.com/techorionai/constellation-email/internal/adapters/memory"
	"github.com/techorionai/constellation-email/internal/app/commands"
	"github.com/techorionai/constellation-email/internal/domain"
	httpapi "github.com/techorionai/constellation-email/internal/handlers/http"
	"github.com/techorionai/constellation-email/internal/ports/deliveries"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
)

// funcDecoder is a decoder with a function. It records the last request.
type funcDecoder struct {
	mu   sync.Mutex
	f    func(providernotices.Raw) (providernotices.Notification, error)
	last providernotices.Raw
}

func (d *funcDecoder) Decode(_ context.Context, raw providernotices.Raw) (providernotices.Notification, error) {
	d.mu.Lock()
	d.last = raw
	d.mu.Unlock()
	return d.f(raw)
}

// failStore wraps the memory store and fails on request.
type failStore struct {
	*memadapter.Deliveries
	err error
}

func (s failStore) Record(ctx context.Context, p, id string, at time.Time) (bool, error) {
	if s.err != nil {
		return false, s.err
	}
	return s.Deliveries.Record(ctx, p, id, at)
}

type notifyEnv struct {
	handler http.Handler
	dec     *funcDecoder
	gate    *commands.NotificationGate
	store   *failStore
}

func okDecoder(providernotices.Raw) (providernotices.Notification, error) {
	return providernotices.Notification{}, nil
}

// newNotifyEnv makes the server with the real command, a decoder for the provider
// key ses, and the middleware of the client address.
func newNotifyEnv(t *testing.T, proxies string, f func(providernotices.Raw) (providernotices.Notification, error)) *notifyEnv {
	t.Helper()
	e := &notifyEnv{dec: &funcDecoder{f: f}, gate: commands.NewNotificationGate(nil)}
	e.store = &failStore{Deliveries: memadapter.NewDeliveries(memadapter.NewMessages())}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tx := &platformmock.Transactor{}
	audit := &platformmock.AuditWriter{}
	refusals, err := commands.NewRefusals(commands.RefusalsDeps{Tx: tx, Writer: audit, Limiter: commands.NewRefusedLimiter(1000, nil), Log: log})
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := commands.NewRecordProviderNotification(commands.RecordProviderNotificationDeps{
		Base:     commands.Base{Tx: tx, Audit: audit, Refusals: refusals, Log: log, ClientID: "email"},
		Decoders: providernotices.Static{"ses": e.dec}, Store: e.store, Gate: e.gate, Events: &platformmock.OutboxWriter{},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httpapi.New(httpapi.Deps{
		RecordProviderNotification: cmd, NotificationGate: e.gate, Scopes: mustTable(t), Log: log,
	})
	var prefixes []netip.Prefix
	if proxies != "" {
		cfg, err := clientinfo.ParseTrustedProxies(proxies)
		if err != nil {
			t.Fatal(err)
		}
		prefixes = cfg.TrustedProxies
	}
	e.handler = clientinfo.Middleware(clientinfo.Config{TrustedProxies: prefixes})(srv.Handler())
	return e
}

type reply struct {
	code   int
	header http.Header
	body   string
}

func (e *notifyEnv) post(path, contentType, remote string, body []byte, mod func(*http.Request)) reply {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if remote != "" {
		req.RemoteAddr = remote
	}
	if mod != nil {
		mod(req)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return reply{rec.Code, rec.Header(), rec.Body.String()}
}

func (r reply) problemCode(t *testing.T) string {
	t.Helper()
	var p struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal([]byte(r.body), &p); err != nil {
		t.Fatalf("the body is not a problem: %q", r.body)
	}
	return p.Code
}

const notifyPath = "/v1/provider-notifications/ses"

// U10: the handler. The route has no token. The checks and the results of the
// contract: a provider key with no decoder gives 403, as the contract says, the
// same result as a failed check. The decoder errors give 403 and 400. The limits
// give 400, 413, and 429.
func TestU10_ProviderNotificationRoute(t *testing.T) {
	t.Run("responses of the command", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
			want int
			code string
		}{
			{"refused", providernotices.Refused("signature-secret-reason"), 403, "notification_refused"},
			{"malformed", providernotices.Malformed("ses_json"), 400, "invalid_notification"},
			{"unavailable", providernotices.Unavailable("cert_download"), 503, "unavailable"},
		} {
			e := newNotifyEnv(t, "", func(providernotices.Raw) (providernotices.Notification, error) {
				return providernotices.Notification{}, tc.err
			})
			r := e.post(notifyPath, "text/plain; charset=UTF-8", "192.0.2.1:1234", []byte("{}"), nil)
			if r.code != tc.want || r.problemCode(t) != tc.code {
				t.Errorf("%s: status %d body %s", tc.name, r.code, r.body)
			}
			if strings.Contains(r.body, "secret-reason") || strings.Contains(r.body, "ses_json") {
				t.Errorf("%s: the problem names the failed check: %s", tc.name, r.body)
			}
			if r.header.Get("Cache-Control") != "no-store" || r.header.Get("Pragma") != "no-cache" {
				t.Errorf("%s: no cache headers: %v", tc.name, r.header)
			}
		}
	})

	t.Run("a provider key with no decoder", func(t *testing.T) {
		e := newNotifyEnv(t, "", okDecoder)
		r := e.post("/v1/provider-notifications/smtp", "text/plain", "192.0.2.1:1", []byte("x"), nil)
		if r.code != 403 || r.problemCode(t) != "notification_refused" {
			t.Errorf("status %d body %s, want the same 403 as a failed check", r.code, r.body)
		}
	})

	t.Run("the route needs no token and the decoder gets the headers and the body", func(t *testing.T) {
		e := newNotifyEnv(t, "", okDecoder)
		r := e.post(notifyPath, "text/plain; charset=UTF-8", "192.0.2.1:1", []byte("hello"), func(r *http.Request) {
			r.Header.Set("X-Provider-Header", "value-1")
		})
		if r.code != 204 || r.body != "" || r.header.Get("Cache-Control") != "no-store" || r.header.Get("Pragma") != "no-cache" {
			t.Fatalf("status %d, body %q, headers %v", r.code, r.body, r.header)
		}
		raw := e.dec.last
		if string(raw.Body) != "hello" || raw.Headers["X-Provider-Header"][0] != "value-1" || raw.ReceivedAt.IsZero() {
			t.Errorf("the decoder got %+v", raw)
		}
	})

	t.Run("media type", func(t *testing.T) {
		e := newNotifyEnv(t, "", okDecoder)
		for ct, want := range map[string]int{"application/json": 400, "": 400, "text/plain": 204, "text/plain; charset=utf-8": 204} {
			if r := e.post(notifyPath, ct, "192.0.2.1:1", []byte("x"), nil); r.code != want {
				t.Errorf("Content-Type %q: status %d, want %d (%s)", ct, r.code, want, r.body)
			}
		}
		r := e.post(notifyPath, "application/json", "192.0.2.1:1", []byte("x"), nil)
		if r.problemCode(t) != "invalid_notification" {
			t.Errorf("body = %s", r.body)
		}
	})

	t.Run("body limit", func(t *testing.T) {
		e := newNotifyEnv(t, "", okDecoder)
		if r := e.post(notifyPath, "text/plain", "192.0.2.1:1", bytes.Repeat([]byte("a"), 512<<10), nil); r.code != 204 {
			t.Errorf("512 KiB: status %d (%s)", r.code, r.body)
		}
		if got := len(e.dec.last.Body); got != 512<<10 {
			t.Errorf("the decoder got %d bytes", got)
		}
		r := e.post(notifyPath, "text/plain", "192.0.2.1:1", bytes.Repeat([]byte("a"), 512<<10+1), nil)
		if r.code != 413 || r.problemCode(t) != "content_too_large" {
			t.Errorf("512 KiB plus 1: status %d body %s", r.code, r.body)
		}
		// A body of unknown length (chunked) has the same limit.
		r = e.post(notifyPath, "text/plain", "192.0.2.1:1", bytes.Repeat([]byte("a"), 512<<10+1), func(req *http.Request) { req.ContentLength = -1 })
		if r.code != 413 {
			t.Errorf("chunked: status %d", r.code)
		}
	})

	t.Run("header limit", func(t *testing.T) {
		e := newNotifyEnv(t, "", okDecoder)
		r := e.post(notifyPath, "text/plain", "192.0.2.1:1", []byte("x"), func(req *http.Request) {
			for i := range 101 {
				req.Header.Set(fmt.Sprintf("X-H-%d", i), "v")
			}
		})
		if r.code != 400 || r.problemCode(t) != "invalid_notification" {
			t.Errorf("101 headers: status %d body %s", r.code, r.body)
		}
		r = e.post(notifyPath, "text/plain", "192.0.2.1:1", []byte("x"), func(req *http.Request) {
			req.Header.Set("X-Big", strings.Repeat("v", 33<<10))
		})
		if r.code != 400 {
			t.Errorf("33 KiB of headers: status %d", r.code)
		}
	})

	t.Run("store errors", func(t *testing.T) {
		msg := providernotices.Notification{Delivery: []domain.DeliveryEvent{{
			ProviderRef: domain.ProviderRef{Provider: "ses", ID: "m"}, Kind: domain.DeliveryDelivered, NotificationID: "n",
			Recipients: []domain.Address{"a@example.test"},
		}}}
		e := newNotifyEnv(t, "", func(providernotices.Raw) (providernotices.Notification, error) { return msg, nil })
		e.store.err = errors.New("boom")
		if r := e.post(notifyPath, "text/plain", "192.0.2.1:1", []byte("x"), nil); r.code != 500 || strings.Contains(r.body, "boom") {
			t.Errorf("store error: status %d body %s", r.code, r.body)
		}
		e.store.err = deliveries.ErrUnavailable
		r := e.post(notifyPath, "text/plain", "192.0.2.1:1", []byte("x"), nil)
		if r.code != 503 || r.header.Get("Retry-After") == "" || r.problemCode(t) != "unavailable" {
			t.Errorf("unavailable: status %d headers %v body %s", r.code, r.header, r.body)
		}
	})

	t.Run("51 accepted notifications in 1 second, and a flood of refused requests", func(t *testing.T) {
		e := newNotifyEnv(t, "", okDecoder)
		for i := range 50 {
			if r := e.post(notifyPath, "text/plain", "192.0.2.1:1", []byte("x"), nil); r.code != 204 {
				t.Fatalf("request %d: status %d", i, r.code)
			}
		}
		r := e.post(notifyPath, "text/plain", "192.0.2.1:1", []byte("x"), nil)
		if r.code != 429 || r.header.Get("Retry-After") == "" || r.header.Get("Cache-Control") != "no-store" {
			t.Errorf("51st request: status %d headers %v", r.code, r.header)
		}

		f := newNotifyEnv(t, "", func(raw providernotices.Raw) (providernotices.Notification, error) {
			if string(raw.Body) == "bad" {
				return providernotices.Notification{}, providernotices.Refused("signature")
			}
			return providernotices.Notification{}, nil
		})
		for range 6 {
			f.post(notifyPath, "text/plain", "198.51.100.1:1", []byte("bad"), nil)
		}
		r = f.post(notifyPath, "text/plain", "198.51.100.1:1", []byte("bad"), nil)
		if r.code != 429 || r.header.Get("Retry-After") != "10" {
			t.Errorf("a flood address: status %d headers %v", r.code, r.header)
		}
		if r := f.post(notifyPath, "text/plain", "198.51.100.2:1", []byte("good"), nil); r.code != 204 {
			t.Errorf("a valid notification from another address: status %d", r.code)
		}
	})
}

// R1: a request that the route or the decoder rejects counts as a refused request
// of its source, and does not use the window of the provider key. An address that
// sends malformed requests gets 429, and a valid notification from another address
// gets 204. An IPv6 source is one key for its /64 network.
func TestR1_RejectedRequestsDoNotBlockTheRoute(t *testing.T) {
	t.Run("malformed requests of one address", func(t *testing.T) {
		e := newNotifyEnv(t, "", okDecoder)
		blocked := 0
		for range 60 {
			if r := e.post(notifyPath, "text/plain", "192.0.2.77:1", nil, func(req *http.Request) { req.Header.Set("Content-Type", "application/octet-stream") }); r.code == 429 {
				blocked++
			}
		}
		if blocked < 50 {
			t.Errorf("the attacker got 429 %d times, want at least 50", blocked)
		}
		if r := e.post(notifyPath, "text/plain", "198.51.100.2:1", []byte("good"), nil); r.code != 204 {
			t.Errorf("a valid notification from another address: status %d, want 204", r.code)
		}
	})
	t.Run("malformed bodies of one address", func(t *testing.T) {
		e := newNotifyEnv(t, "", func(providernotices.Raw) (providernotices.Notification, error) {
			return providernotices.Notification{}, providernotices.Malformed("ses_json")
		})
		for range 60 {
			e.post(notifyPath, "text/plain", "192.0.2.78:1", []byte("x"), nil)
		}
		e.dec.f = func(providernotices.Raw) (providernotices.Notification, error) {
			return providernotices.Notification{}, nil
		}
		if r := e.post(notifyPath, "text/plain", "192.0.2.78:1", []byte("x"), nil); r.code != 429 {
			t.Errorf("the same address: status %d, want 429", r.code)
		}
		if r := e.post(notifyPath, "text/plain", "198.51.100.2:1", []byte("good"), nil); r.code != 204 {
			t.Errorf("another address: status %d, want 204", r.code)
		}
	})
	t.Run("addresses of one IPv6 network are one source", func(t *testing.T) {
		e := newNotifyEnv(t, "", okDecoder)
		for i := range 8 {
			e.post(notifyPath, "application/json", fmt.Sprintf("[2001:db8:1:2::%x]:1", i+1), nil, nil)
		}
		if r := e.post(notifyPath, "text/plain", "[2001:db8:1:2:ffff::9]:1", []byte("x"), nil); r.code != 429 {
			t.Errorf("a new address of the same /64: status %d, want 429", r.code)
		}
		if r := e.post(notifyPath, "text/plain", "[2001:db8:1:3::1]:1", []byte("x"), nil); r.code != 204 {
			t.Errorf("an address of another /64: status %d, want 204", r.code)
		}
	})
}

// U14: the client address of decision D18 for the limit of refused requests.
func TestU14_ClientAddress(t *testing.T) {
	bad := func(raw providernotices.Raw) (providernotices.Notification, error) {
		if string(raw.Body) == "bad" {
			return providernotices.Notification{}, providernotices.Refused("signature")
		}
		return providernotices.Notification{}, nil
	}
	xff := func(v string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("X-Forwarded-For", v) }
	}
	flood := func(e *notifyEnv, remote string, header func(i int) string, n int) {
		for i := range n {
			e.post(notifyPath, "text/plain", remote, []byte("bad"), xff(header(i)))
		}
	}
	same := func(v string) func(int) string { return func(int) string { return v } }

	t.Run("1 empty list: X-Forwarded-For is ignored", func(t *testing.T) {
		e := newNotifyEnv(t, "", bad)
		flood(e, "192.0.2.50:1", func(i int) string { return fmt.Sprintf("203.0.113.%d", i+1) }, 6)
		if r := e.post(notifyPath, "text/plain", "192.0.2.50:1", []byte("good"), xff("203.0.113.99")); r.code != 429 {
			t.Errorf("status %d, want 429: the key is the remote address", r.code)
		}
	})
	t.Run("2 and 4 trusted proxy: the client is the first address that is not trusted", func(t *testing.T) {
		e := newNotifyEnv(t, "10.0.0.0/8", bad)
		flood(e, "10.0.0.5:1", same("198.51.100.9, 203.0.113.7"), 6)
		if r := e.post(notifyPath, "text/plain", "10.0.0.5:1", []byte("good"), xff("198.51.100.9, 203.0.113.7")); r.code != 429 {
			t.Errorf("client 203.0.113.7: status %d, want 429", r.code)
		}
		if r := e.post(notifyPath, "text/plain", "10.0.0.5:1", []byte("good"), xff("198.51.100.9, 203.0.113.8")); r.code != 204 {
			t.Errorf("client 203.0.113.8: status %d, want 204", r.code)
		}
	})
	t.Run("3 remote address that is not trusted", func(t *testing.T) {
		e := newNotifyEnv(t, "10.0.0.0/8", bad)
		flood(e, "192.0.2.50:1", same("203.0.113.7"), 6)
		if r := e.post(notifyPath, "text/plain", "192.0.2.50:1", []byte("good"), xff("203.0.113.8")); r.code != 429 {
			t.Errorf("status %d, want 429: the key is the remote address", r.code)
		}
	})
	t.Run("5 a value that is not an IP address", func(t *testing.T) {
		e := newNotifyEnv(t, "10.0.0.0/8", bad)
		flood(e, "10.0.0.5:1", same("203.0.113.7, not-an-ip"), 6)
		// The client is the last trusted address, the proxy. A valid client
		// through the same proxy has its own key.
		if r := e.post(notifyPath, "text/plain", "10.0.0.5:1", []byte("good"), xff("also-bad")); r.code != 429 {
			t.Errorf("status %d, want 429: the key is the proxy address", r.code)
		}
		if r := e.post(notifyPath, "text/plain", "10.0.0.5:1", []byte("good"), xff("203.0.113.8")); r.code != 204 {
			t.Errorf("status %d, want 204", r.code)
		}
	})
}
