// Package ses is the AWS SES adapter of the provider port mailsender.Sender. It
// uses the SES API v2 operation SendEmail with raw content, so the message is the
// same as the message of the SMTP adapter. It maps each SDK error to the domain
// send types. No text of an SDK error leaves the package (decision D17).
package ses

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsv4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/aws/smithy-go"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/mailsender"
)

// Provider is the name of the provider in the reference of a send result.
const Provider = "ses"

// Limits of the config and of SES.
const (
	DefaultTimeout            = 30 * time.Second
	MinTimeout                = time.Second
	MaxTimeout                = 120 * time.Second
	DefaultMaxMessageBytes    = 10 << 20
	MinMaxMessageBytes        = 4 << 20
	MaxMaxMessageBytes        = 28 << 20
	maxRecipients             = 50
	defaultRegionDomain       = "email.amazonses.com"
	defaultRegionDomainRegion = "us-east-1"
)

// Reason codes of the SES errors. They go to the logs only.
const (
	reasonAccountSuspended   = "account_suspended"
	reasonSendingPaused      = "sending_paused"
	reasonMailFromNotVerif   = "mail_from_not_verified"
	reasonConfigNotFound     = "configuration_not_found"
	reasonThrottled          = "throttled"
	reasonProviderError      = "provider_error"
	reasonBadRequest         = "bad_request"
	reasonUnknownError       = "unknown_error"
	reasonMessageTooLargeSES = domain.ReasonMessageTooLarge
)

// Config is the config of the adapter.
type Config struct {
	Region string
	// ConfigurationSet is optional. Event publishing needs it.
	ConfigurationSet string
	// AccessKeyID and SecretAccessKey are empty to use the default AWS chain
	// (environment, container role, instance role).
	AccessKeyID     string
	SecretAccessKey string
	// Endpoint is for emulators. It must be https unless AllowInsecure is true.
	Endpoint      string
	AllowInsecure bool
	// Timeout is the time limit of one send. It defaults to 30 seconds.
	Timeout time.Duration
	// MaxMessageBytes is the largest message. It defaults to 10 MiB.
	MaxMessageBytes int
}

// Problem is one wrong value of the config. Field is the name of the field of the
// environment variable, for example REGION.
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
		c.MaxMessageBytes = DefaultMaxMessageBytes
	}
	var out []Problem
	add := func(field, rule string) { out = append(out, Problem{Field: field, Rule: rule}) }
	if strings.TrimSpace(c.Region) == "" {
		add("REGION", "is required")
	}
	if c.Timeout < MinTimeout || c.Timeout > MaxTimeout {
		add("TIMEOUT", fmt.Sprintf("must be from %s to %s", MinTimeout, MaxTimeout))
	}
	if c.MaxMessageBytes < MinMaxMessageBytes || c.MaxMessageBytes > MaxMaxMessageBytes {
		add("MAX_MESSAGE_BYTES", fmt.Sprintf("must be from %d to %d", MinMaxMessageBytes, MaxMaxMessageBytes))
	}
	if c.Endpoint != "" {
		u, err := url.Parse(c.Endpoint)
		switch {
		case err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
			add("ENDPOINT", "must be a URL with the scheme https")
		case u.Scheme == "http" && !c.AllowInsecure:
			add("ALLOW_INSECURE", "must be true when ENDPOINT has the scheme http")
		}
	}
	return out
}

// Option changes the sender.
type Option func(*Sender)

// WithEmulatorMessageID makes MessageIDHeader the Message-ID that an SES
// emulator stores. Such an emulator uses the message ID of the send call as the
// whole Message-ID. Only test files and resources/test call it (decision D8).
func WithEmulatorMessageID() Option { return func(s *Sender) { s.emulatorID = true } }

// api is the part of the SES client that the sender uses.
type api interface {
	SendEmail(ctx context.Context, in *sesv2.SendEmailInput, opts ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error)
}

// Sender sends messages with AWS SES.
type Sender struct {
	cfg        Config
	client     api
	emulatorID bool
}

var _ mailsender.Sender = (*Sender)(nil)

// New checks the config and makes the sender. It does not connect. The SDK reads
// the credentials of the default chain when it sends the first message.
func New(ctx context.Context, cfg Config, opts ...Option) (*Sender, error) {
	if ps := cfg.Problems(); len(ps) > 0 {
		errs := make([]error, 0, len(ps))
		for _, p := range ps {
			errs = append(errs, fmt.Errorf("ses: %s %s", p.Field, p.Rule))
		}
		return nil, errors.Join(errs...)
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.MaxMessageBytes == 0 {
		cfg.MaxMessageBytes = DefaultMaxMessageBytes
	}
	loadOpts := []func(*awsconfig.LoadOptions) error{
		awsconfig.WithRegion(cfg.Region),
		// The worker of the service retries. The SDK does not.
		awsconfig.WithRetryMaxAttempts(1),
		awsconfig.WithHTTPClient(awshttp.NewBuildableClient().WithTimeout(cfg.Timeout)),
	}
	if cfg.AccessKeyID != "" {
		loadOpts = append(loadOpts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, "")))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, errors.New("ses: the AWS config is not valid")
	}
	client := sesv2.NewFromConfig(awsCfg, func(o *sesv2.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		}
	})
	s := &Sender{cfg: cfg, client: client}
	for _, o := range opts {
		o(s)
	}
	return s, nil
}

// Capabilities returns the limits of the provider.
func (s *Sender) Capabilities() mailsender.Capabilities {
	return mailsender.Capabilities{DeliveryNotifications: true, MaxRecipients: maxRecipients, MaxMessageBytes: s.cfg.MaxMessageBytes}
}

// regionDomain returns the domain of the Message-ID that SES sends.
func regionDomain(region string) string {
	if region == defaultRegionDomainRegion {
		return defaultRegionDomain
	}
	return region + ".amazonses.com"
}

// messageIDHeader returns the Message-ID header that SES sends for a message ID.
func (s *Sender) messageIDHeader(id string) string {
	if s.emulatorID {
		return "<" + id + ">"
	}
	return "<" + id + "@" + regionDomain(s.cfg.Region) + ">"
}

// Send gives the message to SES. SES gives no rejection for each recipient at the
// send, so the result has no rejected recipient.
func (s *Sender) Send(ctx context.Context, msg mailsender.OutboundMessage) (domain.SendResult, error) {
	if err := ctx.Err(); err != nil {
		return domain.SendResult{}, err
	}
	if len(msg.Raw) > s.cfg.MaxMessageBytes {
		return domain.SendResult{}, &domain.SendError{Kind: domain.FailurePermanent, Reason: reasonMessageTooLargeSES}
	}
	to := make([]string, 0, len(msg.Recipients))
	for _, r := range msg.Recipients {
		to = append(to, string(r))
	}
	in := &sesv2.SendEmailInput{
		FromEmailAddress: aws.String(string(msg.From)),
		Destination:      &types.Destination{ToAddresses: to},
		Content:          &types.EmailContent{Raw: &types.RawMessage{Data: msg.Raw}},
	}
	if s.cfg.ConfigurationSet != "" {
		in.ConfigurationSetName = aws.String(s.cfg.ConfigurationSet)
	}
	callCtx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	out, err := s.client.SendEmail(callCtx, in)
	if err != nil {
		if perr := ctx.Err(); perr != nil {
			return domain.SendResult{}, perr
		}
		return domain.SendResult{}, mapError(callCtx, err)
	}
	id := aws.ToString(out.MessageId)
	if id == "" {
		return domain.SendResult{}, &domain.SendError{Kind: domain.FailureTransient, Reason: reasonProviderError}
	}
	return domain.SendResult{
		Ref:             domain.ProviderRef{Provider: Provider, ID: id},
		MessageIDHeader: s.messageIDHeader(id),
	}, nil
}

// codeMap maps an SES error code to the failure kind and the reason (decision D2).
var codeMap = map[string]domain.SendError{
	"AccountSuspendedException":          {Kind: domain.FailureProviderUnavailable, Reason: reasonAccountSuspended},
	"SendingPausedException":             {Kind: domain.FailureProviderUnavailable, Reason: reasonSendingPaused},
	"MailFromDomainNotVerifiedException": {Kind: domain.FailureProviderUnavailable, Reason: reasonMailFromNotVerif},
	"NotFoundException":                  {Kind: domain.FailureProviderUnavailable, Reason: reasonConfigNotFound},
	"AccessDeniedException":              {Kind: domain.FailureProviderUnavailable, Reason: domain.ReasonAuthFailed},
	"UnrecognizedClientException":        {Kind: domain.FailureProviderUnavailable, Reason: domain.ReasonAuthFailed},
	"InvalidClientTokenId":               {Kind: domain.FailureProviderUnavailable, Reason: domain.ReasonAuthFailed},
	"InvalidSignatureException":          {Kind: domain.FailureProviderUnavailable, Reason: domain.ReasonAuthFailed},
	"SignatureDoesNotMatch":              {Kind: domain.FailureProviderUnavailable, Reason: domain.ReasonAuthFailed},
	"ExpiredTokenException":              {Kind: domain.FailureProviderUnavailable, Reason: domain.ReasonAuthFailed},
	"TooManyRequestsException":           {Kind: domain.FailureTransient, Reason: reasonThrottled},
	"LimitExceededException":             {Kind: domain.FailureTransient, Reason: reasonThrottled},
	"ThrottlingException":                {Kind: domain.FailureTransient, Reason: reasonThrottled},
	"Throttling":                         {Kind: domain.FailureTransient, Reason: reasonThrottled},
	"RequestLimitExceeded":               {Kind: domain.FailureTransient, Reason: reasonThrottled},
	"MessageRejected":                    {Kind: domain.FailurePermanent, Reason: domain.ReasonMessageRejected},
	"BadRequestException":                {Kind: domain.FailurePermanent, Reason: reasonBadRequest},
	"InternalFailure":                    {Kind: domain.FailureTransient, Reason: reasonProviderError},
	"ServiceUnavailable":                 {Kind: domain.FailureTransient, Reason: reasonProviderError},
	"InternalServiceErrorException":      {Kind: domain.FailureTransient, Reason: reasonProviderError},
	"ServiceUnavailableException":        {Kind: domain.FailureTransient, Reason: reasonProviderError},
	"RequestTimeout":                     {Kind: domain.FailureTransient, Reason: domain.ReasonTimeout},
	"RequestTimeoutException":            {Kind: domain.FailureTransient, Reason: domain.ReasonTimeout},
	"MissingAuthenticationToken":         {Kind: domain.FailureProviderUnavailable, Reason: domain.ReasonAuthFailed},
	"IncompleteSignature":                {Kind: domain.FailureProviderUnavailable, Reason: domain.ReasonAuthFailed},
	"InvalidAccessKeyId":                 {Kind: domain.FailureProviderUnavailable, Reason: domain.ReasonAuthFailed},
	"UnauthorizedOperation":              {Kind: domain.FailureProviderUnavailable, Reason: domain.ReasonAuthFailed},
	"AuthFailure":                        {Kind: domain.FailureProviderUnavailable, Reason: domain.ReasonAuthFailed},
}

// mapError maps an error of the SDK to a *domain.SendError. The result has the
// kind and a fixed reason code and no text of the SDK. callCtx is the context of
// the call with the time limit.
func mapError(callCtx context.Context, err error) error {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		if m, ok := codeMap[apiErr.ErrorCode()]; ok {
			return &domain.SendError{Kind: m.Kind, Reason: m.Reason}
		}
	}
	var signErr *awsv4.SigningError
	if errors.As(err, &signErr) {
		// The credentials chain gave no credentials.
		return &domain.SendError{Kind: domain.FailureProviderUnavailable, Reason: domain.ReasonAuthFailed}
	}
	if errors.Is(callCtx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return &domain.SendError{Kind: domain.FailureTransient, Reason: domain.ReasonTimeout}
	}
	var respErr *awshttp.ResponseError
	if errors.As(err, &respErr) {
		status := respErr.HTTPStatusCode()
		switch {
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			return &domain.SendError{Kind: domain.FailureProviderUnavailable, Reason: domain.ReasonAuthFailed}
		case status == http.StatusTooManyRequests:
			return &domain.SendError{Kind: domain.FailureTransient, Reason: reasonThrottled}
		case status >= 500:
			return &domain.SendError{Kind: domain.FailureTransient, Reason: reasonProviderError}
		}
		return &domain.SendError{Kind: domain.FailureTransient, Reason: reasonUnknownError}
	}
	if apiErr != nil {
		return &domain.SendError{Kind: domain.FailureTransient, Reason: reasonUnknownError}
	}
	// An error with no API code and no response is an error of the network.
	return &domain.SendError{Kind: domain.FailureTransient, Reason: domain.ReasonConnectionFailed}
}
