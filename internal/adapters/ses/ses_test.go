package ses

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/mailsender"
)

type fakeAPI struct {
	err error
	id  string
	in  *sesv2.SendEmailInput
}

func (f *fakeAPI) SendEmail(_ context.Context, in *sesv2.SendEmailInput, _ ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error) {
	f.in = in
	if f.err != nil {
		return nil, f.err
	}
	id := f.id
	return &sesv2.SendEmailOutput{MessageId: &id}, nil
}

func testSender(region string, api api, opts ...Option) *Sender {
	s := &Sender{cfg: Config{Region: region, Timeout: time.Second, MaxMessageBytes: DefaultMaxMessageBytes}, client: api}
	for _, o := range opts {
		o(s)
	}
	return s
}

func outbound() mailsender.OutboundMessage {
	return mailsender.OutboundMessage{
		MessageID: "id", From: "sender@example.test", Recipients: []domain.Address{"a@example.test", "b@example.test"}, Raw: []byte("Subject: x\r\n\r\nbody"),
	}
}

func apiError(code string) error {
	return &smithy.OperationError{ServiceID: "SESv2", OperationName: "SendEmail", Err: &smithy.GenericAPIError{
		Code: code, Message: "The identity victim@leak.test is not verified",
	}}
}

// U1: the error map of decision D2. Each error gives the kind and the reason code.
// The result is a *domain.SendError with no SES text and no address.
func TestU1_ErrorMap(t *testing.T) {
	type want struct {
		kind   domain.SendFailureKind
		reason string
	}
	cases := map[string]want{}
	for _, c := range []string{
		"AccessDeniedException", "UnrecognizedClientException", "InvalidClientTokenId", "InvalidSignatureException",
		"SignatureDoesNotMatch", "ExpiredTokenException",
	} {
		cases[c] = want{domain.FailureProviderUnavailable, "auth_failed"}
	}
	cases["AccountSuspendedException"] = want{domain.FailureProviderUnavailable, "account_suspended"}
	cases["SendingPausedException"] = want{domain.FailureProviderUnavailable, "sending_paused"}
	cases["MailFromDomainNotVerifiedException"] = want{domain.FailureProviderUnavailable, "mail_from_not_verified"}
	cases["NotFoundException"] = want{domain.FailureProviderUnavailable, "configuration_not_found"}
	cases["TooManyRequestsException"] = want{domain.FailureTransient, "throttled"}
	cases["LimitExceededException"] = want{domain.FailureTransient, "throttled"}
	cases["ThrottlingException"] = want{domain.FailureTransient, "throttled"}
	cases["MessageRejected"] = want{domain.FailurePermanent, "message_rejected"}
	cases["BadRequestException"] = want{domain.FailurePermanent, "bad_request"}
	cases["SomethingNew"] = want{domain.FailureTransient, "unknown_error"}
	for code, w := range cases {
		t.Run(code, func(t *testing.T) {
			_, err := testSender("us-east-1", &fakeAPI{err: apiError(code)}).Send(context.Background(), outbound())
			var se *domain.SendError
			if !errors.As(err, &se) {
				t.Fatalf("error = %T %v, want a *domain.SendError", err, err)
			}
			if se.Kind != w.kind || se.Reason != w.reason {
				t.Errorf("error = %s/%s, want %s/%s", se.Kind, se.Reason, w.kind, w.reason)
			}
			if text := err.Error(); text != fmt.Sprintf("send failed: %s (%s)", w.kind, w.reason) {
				t.Errorf("the error text has SES text: %q", text)
			}
		})
	}

	t.Run("an HTTP 5xx status", func(t *testing.T) {
		resp := &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
			Response: &smithyhttp.Response{Response: &http.Response{StatusCode: 503}}, Err: errors.New("down victim@leak.test"),
		}}
		_, err := testSender("us-east-1", &fakeAPI{err: resp}).Send(context.Background(), outbound())
		var se *domain.SendError
		if !errors.As(err, &se) || se.Kind != domain.FailureTransient || se.Reason != "provider_error" || strings.Contains(err.Error(), "@") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("a timeout", func(t *testing.T) {
		_, err := testSender("us-east-1", &fakeAPI{err: context.DeadlineExceeded}).Send(context.Background(), outbound())
		var se *domain.SendError
		if !errors.As(err, &se) || se.Kind != domain.FailureTransient || se.Reason != domain.ReasonTimeout {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("a network error", func(t *testing.T) {
		netErr := &net.OpError{Op: "dial", Err: fmt.Errorf("connection refused to victim@leak.test")}
		_, err := testSender("us-east-1", &fakeAPI{err: netErr}).Send(context.Background(), outbound())
		var se *domain.SendError
		if !errors.As(err, &se) || se.Kind != domain.FailureTransient || se.Reason != domain.ReasonConnectionFailed || strings.Contains(err.Error(), "@") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("a cancelled context is a context error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := testSender("us-east-1", &fakeAPI{err: apiError("MessageRejected")}).Send(ctx, outbound())
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
	})

	t.Run("a message over the limit is permanent", func(t *testing.T) {
		s := testSender("us-east-1", &fakeAPI{})
		s.cfg.MaxMessageBytes = 4
		_, err := s.Send(context.Background(), outbound())
		var se *domain.SendError
		if !errors.As(err, &se) || se.Kind != domain.FailurePermanent || se.Reason != domain.ReasonMessageTooLarge {
			t.Errorf("error = %v", err)
		}
	})
}

// U13: the Message-ID header that SES sends. The domain depends on the region.
func TestU13_MessageIDHeader(t *testing.T) {
	for region, want := range map[string]string{
		"us-east-1": "<abc@email.amazonses.com>",
		"eu-west-1": "<abc@eu-west-1.amazonses.com>",
	} {
		res, err := testSender(region, &fakeAPI{id: "abc"}).Send(context.Background(), outbound())
		if err != nil {
			t.Fatal(err)
		}
		if res.MessageIDHeader != want || res.Ref != (domain.ProviderRef{Provider: "ses", ID: "abc"}) || len(res.Rejected) != 0 {
			t.Errorf("%s: result = %+v, want the header %s", region, res, want)
		}
	}
	res, err := testSender("us-east-1", &fakeAPI{id: "x@email.amazonses.com"}, WithEmulatorMessageID()).Send(context.Background(), outbound())
	if err != nil || res.MessageIDHeader != "<x@email.amazonses.com>" {
		t.Errorf("emulator form: result = %+v, error = %v", res, err)
	}
}

// The send gives all recipients as envelope recipients and the raw bytes as the
// content. The configuration set is optional.
func TestSendInput(t *testing.T) {
	f := &fakeAPI{id: "abc"}
	s := testSender("us-east-1", f)
	s.cfg.ConfigurationSet = "cfg"
	if _, err := s.Send(context.Background(), outbound()); err != nil {
		t.Fatal(err)
	}
	in := f.in
	if got := strings.Join(in.Destination.ToAddresses, ","); got != "a@example.test,b@example.test" {
		t.Errorf("destination = %s", got)
	}
	if string(in.Content.Raw.Data) != "Subject: x\r\n\r\nbody" || *in.FromEmailAddress != "sender@example.test" || *in.ConfigurationSetName != "cfg" {
		t.Errorf("input = %+v", in)
	}
	caps := s.Capabilities()
	if !caps.DeliveryNotifications || caps.MaxRecipients != 50 || caps.MaxMessageBytes != DefaultMaxMessageBytes {
		t.Errorf("capabilities = %+v", caps)
	}
}

func TestConfigProblems(t *testing.T) {
	ok := Config{Region: "us-east-1"}
	if ps := ok.Problems(); len(ps) != 0 {
		t.Fatalf("problems = %+v", ps)
	}
	for name, tc := range map[string]struct {
		cfg   Config
		field string
	}{
		"no region":              {Config{}, "REGION"},
		"timeout of 200s":        {Config{Region: "r", Timeout: 200 * time.Second}, "TIMEOUT"},
		"30 MiB":                 {Config{Region: "r", MaxMessageBytes: 30 << 20}, "MAX_MESSAGE_BYTES"},
		"3 MiB":                  {Config{Region: "r", MaxMessageBytes: 3 << 20}, "MAX_MESSAGE_BYTES"},
		"http endpoint no allow": {Config{Region: "r", Endpoint: "http://localhost:4566"}, "ALLOW_INSECURE"},
		"endpoint not a URL":     {Config{Region: "r", Endpoint: "localhost"}, "ENDPOINT"},
	} {
		found := false
		for _, p := range tc.cfg.Problems() {
			found = found || p.Field == tc.field
		}
		if !found {
			t.Errorf("%s: no problem for %s: %+v", name, tc.field, tc.cfg.Problems())
		}
	}
	if ps := (Config{Region: "r", Endpoint: "http://localhost:4566", AllowInsecure: true}).Problems(); len(ps) != 0 {
		t.Errorf("problems = %+v", ps)
	}
}
