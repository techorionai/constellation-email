package config

import (
	"fmt"
	"time"
)

// Limits of the inbound config.
const (
	MinInboundMessageBytes    = 1 << 20
	MaxInboundMessageBytes    = 40 << 20
	MinInboundConcurrency     = 1
	MaxInboundConcurrency     = 8
	MinInboundMaxAge          = time.Hour
	MaxInboundMaxAge          = 48 * time.Hour
	MinInboundProcessTimeout  = 30 * time.Second
	MaxInboundProcessTimeout  = 15 * time.Minute
	MinAttachmentConcurrency  = 1
	MaxAttachmentConcurrency  = 16
	MinInboundPollInterval    = 10 * time.Millisecond
	MaxInboundPollInterval    = time.Minute
	MaxInboundAttemptsAllowed = 100
)

// Inbound is the provider-neutral config of the inbound email. The settings do
// not change for a later provider (decision D15).
type Inbound struct {
	// Enabled turns on the storage of the received messages. The default is
	// false, so an install that does not use inbound email keeps the behavior of
	// v0.2.0.
	Enabled bool `env:"ENABLED" envDefault:"false"`
	// MaxMessageBytes is the largest raw message. A larger message fails with
	// too_large.
	MaxMessageBytes int64 `env:"MAX_MESSAGE_BYTES" envDefault:"41943040"`
	// Concurrency is the number of processors.
	Concurrency  int           `env:"CONCURRENCY" envDefault:"1"`
	PollInterval time.Duration `env:"POLL_INTERVAL" envDefault:"5s"`
	MaxAttempts  int           `env:"MAX_ATTEMPTS" envDefault:"10"`
	// MaxAge is the time, from the receive time, after which a message that the
	// processor cannot read fails. It must be less than the retention period.
	MaxAge time.Duration `env:"MAX_AGE" envDefault:"24h"`
	// ProcessTimeout is the time limit of the read and the parse of one message.
	ProcessTimeout time.Duration `env:"PROCESS_TIMEOUT" envDefault:"5m"`
	// AttachmentConcurrency is the number of attachment reads at the same time.
	AttachmentConcurrency int `env:"ATTACHMENT_CONCURRENCY" envDefault:"4"`
}

// SESInbound is the config of the SES receiving and of the S3 store of the
// messages. The service reads it only when EMAIL_PROVIDER is ses.
type SESInbound struct {
	// S3Bucket is the bucket of the S3 action. An empty value means that the
	// service has no stored form, and it refuses a notice with a stored message.
	S3Bucket string `env:"S3_BUCKET"`
	// S3Prefix is the start of each object key of the S3 action.
	S3Prefix string `env:"S3_PREFIX"`
	// S3Region is the region of the bucket. An empty value means EMAIL_SES__REGION.
	S3Region string `env:"S3_REGION"`
	// S3Endpoint is for emulators. It is only for S3. It is not the SES endpoint.
	// It must be https unless EMAIL_SES__ALLOW_INSECURE is true.
	S3Endpoint string        `env:"S3_ENDPOINT"`
	S3Timeout  time.Duration `env:"S3_TIMEOUT" envDefault:"60s"`
}

// InboundMessageRetentionPeriod returns the period of the retention job of the
// inbound messages.
func (c Config) InboundMessageRetentionPeriod() time.Duration {
	if p := c.Retention.InboundMessages.Period; p > 0 {
		return p
	}
	return DefaultInboundMessageRetentionPeriod
}

func (c Config) validateInbound() []error {
	i := c.Inbound
	var errs []error
	bad := func(name, rule string) { errs = append(errs, fmt.Errorf("%sINBOUND__%s: %s", Prefix, name, rule)) }
	if i.MaxMessageBytes < MinInboundMessageBytes || i.MaxMessageBytes > MaxInboundMessageBytes {
		bad("MAX_MESSAGE_BYTES", fmt.Sprintf("must be from %d to %d", MinInboundMessageBytes, MaxInboundMessageBytes))
	}
	if i.Concurrency < MinInboundConcurrency || i.Concurrency > MaxInboundConcurrency {
		bad("CONCURRENCY", fmt.Sprintf("must be from %d to %d", MinInboundConcurrency, MaxInboundConcurrency))
	}
	if i.PollInterval < MinInboundPollInterval || i.PollInterval > MaxInboundPollInterval {
		bad("POLL_INTERVAL", "must be from 10ms to 1m")
	}
	if i.MaxAttempts < 1 || i.MaxAttempts > MaxInboundAttemptsAllowed {
		bad("MAX_ATTEMPTS", fmt.Sprintf("must be from 1 to %d", MaxInboundAttemptsAllowed))
	}
	if i.MaxAge < MinInboundMaxAge || i.MaxAge > MaxInboundMaxAge {
		bad("MAX_AGE", "must be from 1h to 48h")
	} else if i.MaxAge >= c.InboundMessageRetentionPeriod() {
		errs = append(errs, fmt.Errorf("%sINBOUND__MAX_AGE: must be less than %sRETENTION__INBOUND_MESSAGES__PERIOD (%s)",
			Prefix, Prefix, c.InboundMessageRetentionPeriod()))
	}
	if i.ProcessTimeout < MinInboundProcessTimeout || i.ProcessTimeout > MaxInboundProcessTimeout {
		bad("PROCESS_TIMEOUT", "must be from 30s to 15m")
	}
	if i.AttachmentConcurrency < MinAttachmentConcurrency || i.AttachmentConcurrency > MaxAttachmentConcurrency {
		bad("ATTACHMENT_CONCURRENCY", fmt.Sprintf("must be from %d to %d", MinAttachmentConcurrency, MaxAttachmentConcurrency))
	}
	return errs
}
