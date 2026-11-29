// Package s3content is the AWS S3 adapter of the provider port
// inboundcontent.Fetcher. It reads the message that SES stored with the S3 action
// of a receipt rule. It maps each SDK error to the errors of the port. No text of
// an SDK error, no bucket name, and no key leave the package (decision D7). The
// adapter does not delete the object. An S3 lifecycle rule of the admin does.
package s3content

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inboundcontent"
)

// Provider is the provider name in a content reference. It is the name that the
// SES notification adapter writes.
const Provider = "ses"

// Limits of the config.
const (
	DefaultTimeout = 60 * time.Second
	MinTimeout     = 5 * time.Second
	MaxTimeout     = 300 * time.Second
)

// Reason codes of the errors. They go to the logs only.
const (
	reasonProvider     = "provider_not_permitted"
	reasonLocation     = "location_not_permitted"
	reasonNoObject     = "no_object"
	reasonTooLarge     = "object_too_large"
	reasonAccessDenied = "access_denied"
	reasonNoBucket     = "no_bucket"
	reasonThrottled    = "throttled"
	reasonStoreError   = "store_error"
	reasonNetwork      = "network_error"
	reasonTimeout      = "timeout"
)

// Config is the config of the adapter.
type Config struct {
	// Bucket is the only bucket that the adapter reads.
	Bucket string
	// Prefix is the start of each permitted object key. It can be empty.
	Prefix string
	Region string
	// AccessKeyID and SecretAccessKey are empty to use the default AWS chain.
	AccessKeyID     string
	SecretAccessKey string
	// Endpoint is for emulators. It must be https unless AllowInsecure is true.
	// It is the S3 endpoint only.
	Endpoint      string
	AllowInsecure bool
	// Timeout is the time limit of one read. It defaults to 60 seconds.
	Timeout time.Duration
}

// Names of the fields in a Problem. The caller maps them to the names of its
// settings. FieldAllowInsecure is the flag that permits a http endpoint.
const (
	FieldBucket        = "S3_BUCKET"
	FieldRegion        = "S3_REGION"
	FieldTimeout       = "S3_TIMEOUT"
	FieldEndpoint      = "S3_ENDPOINT"
	FieldAllowInsecure = "ALLOW_INSECURE"
)

// Problem is one wrong value of the config. Field is one of the Field constants.
type Problem struct {
	Field string
	Rule  string
}

// Problems checks the config and returns each wrong value.
func (c Config) Problems() []Problem {
	if c.Timeout == 0 {
		c.Timeout = DefaultTimeout
	}
	var out []Problem
	add := func(field, rule string) { out = append(out, Problem{Field: field, Rule: rule}) }
	if strings.TrimSpace(c.Bucket) == "" {
		add(FieldBucket, "is required")
	}
	if strings.TrimSpace(c.Region) == "" {
		add(FieldRegion, "is required")
	}
	if c.Timeout < MinTimeout || c.Timeout > MaxTimeout {
		add(FieldTimeout, fmt.Sprintf("must be from %s to %s", MinTimeout, MaxTimeout))
	}
	if c.Endpoint != "" {
		u, err := url.Parse(c.Endpoint)
		switch {
		case err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
			add(FieldEndpoint, "must be a URL with the scheme https, or with the scheme http and the allow flag")
		case u.Scheme == "http" && !c.AllowInsecure:
			add(FieldAllowInsecure, "must be true when the S3 endpoint has the scheme http")
		}
	}
	return out
}

// api is the part of the S3 client that the adapter uses.
type api interface {
	GetObject(ctx context.Context, in *s3.GetObjectInput, opts ...func(*s3.Options)) (*s3.GetObjectOutput, error)
}

// Fetcher reads messages from S3.
type Fetcher struct {
	cfg    Config
	client api
}

var _ inboundcontent.Fetcher = (*Fetcher)(nil)

// New checks the config and makes the fetcher. It does not connect.
func New(ctx context.Context, cfg Config) (*Fetcher, error) {
	if ps := cfg.Problems(); len(ps) > 0 {
		errs := make([]error, 0, len(ps))
		for _, p := range ps {
			errs = append(errs, fmt.Errorf("s3content: %s %s", p.Field, p.Rule))
		}
		return nil, errors.Join(errs...)
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = DefaultTimeout
	}
	loadOpts := []func(*awsconfig.LoadOptions) error{
		awsconfig.WithRegion(cfg.Region),
		// The processor of the service retries. The SDK does not.
		awsconfig.WithRetryMaxAttempts(1),
		awsconfig.WithHTTPClient(awshttp.NewBuildableClient().WithTimeout(cfg.Timeout)),
	}
	if cfg.AccessKeyID != "" {
		loadOpts = append(loadOpts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, "")))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, errors.New("s3content: the AWS config is not valid")
	}
	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
			o.UsePathStyle = true
		}
	})
	return &Fetcher{cfg: cfg, client: client}, nil
}

// location splits a location into the bucket and the key.
func location(loc string) (bucket, key string, ok bool) {
	bucket, key, ok = strings.Cut(loc, "/")
	return bucket, key, ok && bucket != "" && key != ""
}

// Fetch reads the object at the reference. It refuses with no request a
// reference of another provider, another bucket, or a key outside the prefix. It
// reads a maximum of maxBytes plus 1 byte.
func (f *Fetcher) Fetch(ctx context.Context, ref domain.ContentRef, maxBytes int64) ([]byte, error) {
	if ref.Provider != Provider {
		return nil, inboundcontent.Refused(reasonProvider)
	}
	bucket, key, ok := location(ref.Location)
	if !ok || bucket != f.cfg.Bucket || !strings.HasPrefix(key, f.cfg.Prefix) {
		return nil, inboundcontent.Refused(reasonLocation)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, f.cfg.Timeout)
	defer cancel()
	out, err := f.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key),
		Range: aws.String("bytes=0-" + strconv.FormatInt(maxBytes, 10)),
	})
	if err != nil {
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) && apiErr.ErrorCode() == "InvalidRange" {
			// An object with no bytes has no range.
			return []byte{}, nil
		}
		return nil, mapError(ctx, err)
	}
	defer func() { _ = out.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(out.Body, maxBytes+1))
	if err != nil {
		return nil, mapError(ctx, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, inboundcontent.TooLarge(reasonTooLarge)
	}
	return data, nil
}

// mapError maps an error of the SDK to the errors of the port. It keeps no text
// of the SDK error.
func mapError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
			return context.Canceled
		}
		return inboundcontent.Unavailable(reasonTimeout)
	}
	status := 0
	var re *awshttp.ResponseError
	if errors.As(err, &re) {
		status = re.HTTPStatusCode()
	}
	code := ""
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		code = apiErr.ErrorCode()
	}
	switch {
	case code == "NoSuchKey" || code == "NotFound" || status == http.StatusNotFound && code != "NoSuchBucket":
		return inboundcontent.NotFound(reasonNoObject)
	case code == "NoSuchBucket":
		return inboundcontent.Unavailable(reasonNoBucket)
	case code == "AccessDenied" || status == http.StatusForbidden:
		return inboundcontent.Unavailable(reasonAccessDenied)
	case code == "SlowDown" || code == "Throttling" || code == "ThrottlingException" || code == "RequestLimitExceeded" ||
		code == "TooManyRequestsException" || status == http.StatusTooManyRequests:
		return inboundcontent.Unavailable(reasonThrottled)
	case status >= 500:
		return inboundcontent.Unavailable(reasonStoreError)
	}
	return inboundcontent.Unavailable(reasonNetwork)
}
