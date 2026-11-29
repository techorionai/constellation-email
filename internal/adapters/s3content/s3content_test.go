package s3content

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inboundcontent"
)

type fakeAPI struct {
	calls int
	body  []byte
	err   error
}

func (f *fakeAPI) GetObject(_ context.Context, _ *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(f.body))}, nil
}

func httpErr(status int, err error) error {
	return &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}}, Err: err,
	}}
}

func newFetcher(f *fakeAPI) *Fetcher {
	return &Fetcher{cfg: Config{Bucket: "bkt", Prefix: "mail/", Region: "us-east-1", Timeout: time.Minute}, client: f}
}

var okRef = domain.ContentRef{Provider: Provider, Location: "bkt/mail/m-1"}

// U9: the error map, the location check, and the error text.
func TestU9_ErrorMap(t *testing.T) {
	secretErr := errors.New("SDK text with someone@example.test and bkt/mail/m-1")
	for name, tc := range map[string]struct {
		err  error
		want error
		code string
	}{
		"no_such_key":  {&smithy.GenericAPIError{Code: "NoSuchKey", Message: "x"}, inboundcontent.ErrNotFound, "no_object"},
		"http_404":     {httpErr(404, secretErr), inboundcontent.ErrNotFound, "no_object"},
		"access":       {&smithy.GenericAPIError{Code: "AccessDenied"}, inboundcontent.ErrUnavailable, "access_denied"},
		"throttle":     {&smithy.GenericAPIError{Code: "SlowDown"}, inboundcontent.ErrUnavailable, "throttled"},
		"http_503":     {httpErr(503, secretErr), inboundcontent.ErrUnavailable, "store_error"},
		"timeout":      {context.DeadlineExceeded, inboundcontent.ErrUnavailable, "timeout"},
		"network":      {&net.OpError{Op: "dial", Err: secretErr}, inboundcontent.ErrUnavailable, "network_error"},
		"no_bucket":    {&smithy.GenericAPIError{Code: "NoSuchBucket"}, inboundcontent.ErrUnavailable, "no_bucket"},
		"unknown_text": {secretErr, inboundcontent.ErrUnavailable, "network_error"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := newFetcher(&fakeAPI{err: tc.err}).Fetch(context.Background(), okRef, 1<<20)
			if !errors.Is(err, tc.want) || inboundcontent.Reason(err) != tc.code {
				t.Fatalf("error = %v, want %v with %q", err, tc.want, tc.code)
			}
			if s := err.Error(); strings.Contains(s, "@") || strings.Contains(s, "SDK") || strings.Contains(s, "bkt") {
				t.Errorf("the error text has SDK text: %q", s)
			}
		})
	}
	t.Run("invalid_range_is_an_empty_object", func(t *testing.T) {
		got, err := newFetcher(&fakeAPI{err: &smithy.GenericAPIError{Code: "InvalidRange"}}).Fetch(context.Background(), okRef, 10)
		if err != nil || len(got) != 0 {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("too_large", func(t *testing.T) {
		_, err := newFetcher(&fakeAPI{body: bytes.Repeat([]byte("x"), 11)}).Fetch(context.Background(), okRef, 10)
		if !errors.Is(err, inboundcontent.ErrTooLarge) {
			t.Fatalf("error = %v", err)
		}
		got, err := newFetcher(&fakeAPI{body: bytes.Repeat([]byte("x"), 10)}).Fetch(context.Background(), okRef, 10)
		if err != nil || len(got) != 10 {
			t.Fatalf("exact size: %d, %v", len(got), err)
		}
	})
	t.Run("location_is_checked_before_any_request", func(t *testing.T) {
		api := &fakeAPI{body: []byte("x")}
		f := newFetcher(api)
		for _, ref := range []domain.ContentRef{
			{Provider: "other", Location: "bkt/mail/m-1"},
			{Provider: Provider, Location: "other-bucket/mail/m-1"},
			{Provider: Provider, Location: "bkt/private/m-1"},
			{Provider: Provider, Location: "bkt"},
			{Provider: Provider, Location: ""},
		} {
			if _, err := f.Fetch(context.Background(), ref, 10); !errors.Is(err, inboundcontent.ErrRefused) {
				t.Errorf("%+v: error = %v, want ErrRefused", ref, err)
			}
		}
		if api.calls != 0 {
			t.Errorf("the adapter made %d requests, want 0", api.calls)
		}
	})
}

func TestProblems(t *testing.T) {
	if ps := (Config{Bucket: "b", Region: "r", Timeout: time.Second}).Problems(); len(ps) != 1 || ps[0].Field != "S3_TIMEOUT" {
		t.Errorf("problems = %+v", ps)
	}
	if ps := (Config{Bucket: "b", Region: "r", Endpoint: "http://localhost:1"}).Problems(); len(ps) != 1 || ps[0].Field != FieldAllowInsecure {
		t.Errorf("problems = %+v", ps)
	}
	if ps := (Config{Bucket: "b", Region: "r"}).Problems(); len(ps) != 0 {
		t.Errorf("problems = %+v", ps)
	}
}
