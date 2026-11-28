package sns_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/adapters/sns"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
	"github.com/techorionai/constellation-email/resources/test/snstest"
)

// payload is a PayloadDecoder that counts its calls. It gives one event.
type payload struct{ calls atomic.Int32 }

func (p *payload) DecodePayload(_ context.Context, _ []byte, id string, at time.Time) (providernotices.Notification, error) {
	p.calls.Add(1)
	return providernotices.Notification{Delivery: []domain.DeliveryEvent{{
		ProviderRef: domain.ProviderRef{Provider: "test", ID: "m"}, Kind: domain.DeliveryDelivered,
		Recipients: []domain.Address{"a@example.test"}, At: at, NotificationID: id,
	}}}, nil
}

func newDecoder(t *testing.T, srv *snstest.Server, opts ...sns.Option) (*sns.Decoder, *payload) {
	t.Helper()
	p := &payload{}
	d, err := sns.New(sns.Config{TopicARNs: []string{snstest.TopicARN}, MaxAge: time.Hour}, p, append(srv.Options(), opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return d, p
}

func decode(d *sns.Decoder, body []byte) (providernotices.Notification, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return d.Decode(ctx, providernotices.Raw{Body: body, ReceivedAt: time.Now()})
}

func note(id string, ts time.Time) snstest.Message { return snstest.Notification(id, `{"x":1}`, ts) }

// U5: the checks of decision D6. Each check fails with ErrRefused. The checks (1)
// to (8) make no request to the network. The cert checks (9) to (12) make one
// download. The cache keeps 32 entries or less.
func TestU5_Checks(t *testing.T) {
	now := time.Now()
	srv := snstest.New(t)
	good := srv.Default

	t.Run("a valid message is accepted", func(t *testing.T) {
		d, p := newDecoder(t, srv)
		if n, err := decode(d, good.Sign(note("ok-1", now))); err != nil || len(n.Delivery) != 1 || p.calls.Load() != 1 {
			t.Fatalf("result = %+v, error = %v", n, err)
		}
	})

	type tc struct {
		name string
		msg  func() snstest.Message
	}
	withCert := func(url string) func() snstest.Message {
		return func() snstest.Message { m := note("c", now); m.CertURL = url; return m }
	}
	certPath := strings.TrimPrefix(good.URL, "https://"+snstest.Host)
	noDownload := []tc{
		{"1 signature version 1", func() snstest.Message { m := note("v1", now); m.SignatureVersion = "1"; return m }},
		{"2 unknown type", func() snstest.Message { m := note("t", now); m.Type = "Other"; return m }},
		{"3 unknown topic", func() snstest.Message {
			m := note("topic", now)
			m.TopicARN = "arn:aws:sns:us-east-1:123456789012:other"
			return m
		}},
		{"4a timestamp 2 hours ago", func() snstest.Message { return note("old", now.Add(-2*time.Hour)) }},
		{"4b timestamp 10 minutes in the future", func() snstest.Message { return note("future", now.Add(10*time.Minute)) }},
		{"5a http cert URL", withCert("http://" + snstest.Host + certPath)},
		{"5b cert URL with a port", withCert("https://" + snstest.Host + ":8443" + certPath)},
		{"5c cert URL with user info", withCert("https://user@" + snstest.Host + certPath)},
		{"5d cert URL with a query", withCert(good.URL + "?a=1")},
		{"6 host with a suffix", withCert("https://" + snstest.Host + ".evil.test" + certPath)},
		{"7 region of the host is not the region of the topic", withCert("https://sns.eu-west-1.amazonaws.com" + certPath)},
		{"8 path /x.pem", withCert("https://" + snstest.Host + "/x.pem")},
	}
	for _, c := range noDownload {
		t.Run(c.name, func(t *testing.T) {
			srv.ResetRequests()
			d, p := newDecoder(t, srv)
			_, err := decode(d, good.Sign(c.msg()))
			if !errors.Is(err, providernotices.ErrRefused) {
				t.Fatalf("error = %v, want ErrRefused", err)
			}
			if n := len(srv.Requests()); n != 0 || p.calls.Load() != 0 {
				t.Errorf("the check made %d requests and %d payload calls, want none", n, p.calls.Load())
			}
		})
	}

	download := []struct {
		name string
		spec snstest.CertSpec
	}{
		{"9 certificate of 17 KiB", snstest.CertSpec{Big: true}},
		{"10 redirect on the download", snstest.CertSpec{Redirect: true}},
		{"11 expired certificate", snstest.CertSpec{Expired: true}},
		{"12 certificate of another CA", snstest.CertSpec{OtherCA: true}},
	}
	for _, c := range download {
		t.Run(c.name, func(t *testing.T) {
			srv.ResetRequests()
			cert := srv.NewCert(c.spec)
			d, _ := newDecoder(t, srv)
			_, err := decode(d, cert.Sign(note("dl", now)))
			if !errors.Is(err, providernotices.ErrRefused) {
				t.Fatalf("error = %v, want ErrRefused", err)
			}
			if n := srv.CountRequests("/"); n != 1 {
				t.Errorf("the check made %d requests, want 1: %v", n, srv.Requests())
			}
		})
	}

	t.Run("13 forty cert URLs fill at most 32 cache entries", func(t *testing.T) {
		d, _ := newDecoder(t, srv)
		for i := range 40 {
			c := good.Alias()
			if _, err := decode(d, c.Sign(note(fmt.Sprintf("cache-%d", i), now))); err != nil {
				t.Fatalf("message %d: %v", i, err)
			}
		}
		if n := d.CachedCertificates(); n > 32 {
			t.Errorf("the cache has %d entries, want 32 or less", n)
		}
	})

	t.Run("the cache serves the second message with no download", func(t *testing.T) {
		srv.ResetRequests()
		d, _ := newDecoder(t, srv)
		c := good.Alias()
		for i := range 2 {
			if _, err := decode(d, c.Sign(note(fmt.Sprintf("cached-%d", i), now))); err != nil {
				t.Fatal(err)
			}
		}
		if n := srv.CountRequests("/"); n != 1 {
			t.Errorf("the decoder made %d downloads, want 1", n)
		}
	})

	// R7: a failure of the network is not a refusal. SNS sends the notification
	// again for 503 and does not send it again for 403.
	t.Run("a certificate server that fails gives ErrUnavailable and not ErrRefused", func(t *testing.T) {
		d, p := newDecoder(t, srv)
		cert := srv.NewCert(snstest.CertSpec{ServerError: true})
		_, err := decode(d, cert.Sign(note("unavailable", now)))
		if !errors.Is(err, providernotices.ErrUnavailable) || errors.Is(err, providernotices.ErrRefused) {
			t.Fatalf("error = %v, want ErrUnavailable", err)
		}
		if p.calls.Load() != 0 {
			t.Errorf("the payload decoder ran %d times", p.calls.Load())
		}
	})

	t.Run("a bad signature is refused", func(t *testing.T) {
		d, _ := newDecoder(t, srv)
		other := srv.NewCert(snstest.CertSpec{})
		m := note("sig", now)
		m.CertURL = good.URL // The certificate of good does not match the key of other.
		if _, err := decode(d, other.Sign(m)); !errors.Is(err, providernotices.ErrRefused) {
			t.Fatalf("error = %v, want ErrRefused", err)
		}
	})

	t.Run("a message with no subject and a message with a subject", func(t *testing.T) {
		d, _ := newDecoder(t, srv)
		sub := "Subject text"
		withSubject := note("subject-1", now)
		withSubject.Subject = &sub
		for _, m := range []snstest.Message{note("subject-0", now), withSubject} {
			if _, err := decode(d, good.Sign(m)); err != nil {
				t.Errorf("message with subject %v: %v", m.Subject != nil, err)
			}
		}
	})
}

// U7: the subscription confirmation of decision D7.
func TestU7_SubscriptionConfirmation(t *testing.T) {
	now := time.Now()
	srv := snstest.New(t)
	sub := func(id, url string) []byte {
		return srv.Default.Sign(snstest.Subscription(id, url, now))
	}
	refused := map[string]string{
		"1 another host":                       "https://evil.test/?Action=ConfirmSubscription&TopicArn=" + snstest.TopicARN + "&Token=t",
		"2 topic ARN mismatch in the query":    "https://" + snstest.Host + "/?Action=ConfirmSubscription&TopicArn=arn:aws:sns:us-east-1:123456789012:other&Token=t",
		"3 path that is not /":                 "https://" + snstest.Host + "/x?Action=ConfirmSubscription&TopicArn=" + snstest.TopicARN + "&Token=t",
		"3b action that is not a confirmation": "https://" + snstest.Host + "/?Action=Unsubscribe&TopicArn=" + snstest.TopicARN + "&Token=t",
	}
	for name, url := range refused {
		t.Run(name, func(t *testing.T) {
			srv.ResetRequests()
			d, _ := newDecoder(t, srv)
			_, err := decode(d, sub("s-"+name, url))
			if !errors.Is(err, providernotices.ErrRefused) {
				t.Fatalf("error = %v, want ErrRefused", err)
			}
			if n := srv.CountRequests("/?"); n != 0 {
				t.Errorf("the decoder sent %d GET requests, want none", n)
			}
		})
	}

	t.Run("4 redirect", func(t *testing.T) {
		srv.ResetRequests()
		srv.SetConfirmRedirect(true)
		t.Cleanup(func() { srv.SetConfirmRedirect(false) })
		d, _ := newDecoder(t, srv)
		if _, err := decode(d, sub("s-redirect", snstest.ConfirmURL())); err == nil {
			t.Fatal("want an error")
		}
		if n := srv.CountRequests("/other"); n != 0 {
			t.Errorf("the decoder followed the redirect (%d requests)", n)
		}
		if n := srv.CountRequests("/?"); n != 1 {
			t.Errorf("the decoder sent %d GET requests, want 1", n)
		}
	})

	t.Run("5 slow server", func(t *testing.T) {
		srv.SetConfirmSlow(true)
		t.Cleanup(func() { srv.SetConfirmSlow(false) })
		d, _ := newDecoder(t, srv)
		start := time.Now()
		if _, err := decode(d, sub("s-slow", snstest.ConfirmURL())); err == nil {
			t.Fatal("want an error")
		}
		if d := time.Since(start); d > 6*time.Second {
			t.Errorf("the confirmation took %s, want less than 6s", d)
		}
	})

	t.Run("6 valid host", func(t *testing.T) {
		srv.ResetRequests()
		d, p := newDecoder(t, srv)
		n, err := decode(d, sub("s-ok", snstest.ConfirmURL()))
		if err != nil || len(n.Delivery) != 0 || p.calls.Load() != 0 {
			t.Fatalf("result = %+v, error = %v", n, err)
		}
		if got := srv.CountRequests("/?Action=ConfirmSubscription"); got != 1 {
			t.Errorf("the decoder sent %d GET requests, want 1: %v", got, srv.Requests())
		}
	})

	t.Run("unsubscribe confirmation gives no event", func(t *testing.T) {
		srv.ResetRequests()
		d, _ := newDecoder(t, srv)
		m := snstest.Subscription("u-1", snstest.ConfirmURL(), now)
		m.Type = "UnsubscribeConfirmation"
		n, err := decode(d, srv.Default.Sign(m))
		if err != nil || len(n.Delivery) != 0 || len(srv.Requests()) != 1 {
			t.Fatalf("result = %+v, error = %v, requests = %v", n, err, srv.Requests())
		}
	})
}
