package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/techorionai/constellation-platform-go/retention"
	"github.com/techorionai/constellation-platform-go/secrets"

	"github.com/techorionai/constellation-email/internal/adapters/s3content"
	sesadapter "github.com/techorionai/constellation-email/internal/adapters/ses"
	"github.com/techorionai/constellation-email/internal/adapters/sesnotify"
	snsadapter "github.com/techorionai/constellation-email/internal/adapters/sns"
	"github.com/techorionai/constellation-email/internal/config"
)

// This file is the SES provider. It is the only file of the composition root that
// imports the SES, SNS, and SES notification adapters. The only link from the
// other files is the entry of the map providers (decision D6).

// sesTestOptions are the options that tests give to the SES provider with
// WithProviderOptions("ses", ...).
type sesTestOptions struct {
	ses []sesadapter.Option
	sns []snsadapter.Option
}

// SESTestOptions groups the test options of the SES sender and of the SNS
// decoder for WithProviderOptions("ses", ...). Tests use it. Production code does
// not.
func SESTestOptions(sesOpts []sesadapter.Option, snsOpts []snsadapter.Option) any {
	return sesTestOptions{ses: sesOpts, sns: snsOpts}
}

func sesConfig(cfg config.Config) sesadapter.Config {
	s := cfg.SES
	return sesadapter.Config{
		Region: s.Region, ConfigurationSet: s.ConfigurationSet, AccessKeyID: s.AccessKeyID, Endpoint: s.Endpoint,
		AllowInsecure: s.AllowInsecure, Timeout: s.Timeout, MaxMessageBytes: s.MaxMessageBytes,
	}
}

func snsConfig(cfg config.Config) snsadapter.Config {
	return snsadapter.Config{TopicARNs: cfg.SES.SNS.TopicARNs, MaxAge: cfg.SES.SNS.MaxAge}
}

func sesProblems(cfg config.Config) []error {
	var errs []error
	for _, p := range sesConfig(cfg).Problems() {
		errs = append(errs, fmt.Errorf("%sSES__%s: %s", config.Prefix, p.Field, p.Rule))
	}
	if cfg.SES.AccessKeyID != "" && cfg.SES.SecretAccessKeySecret == "" {
		errs = append(errs, fmt.Errorf("%sSES__SECRET_ACCESS_KEY_SECRET: is required when an access key ID is set", config.Prefix))
	}
	for _, p := range snsConfig(cfg).Problems() {
		field, rule, _ := strings.Cut(p, ": ")
		errs = append(errs, fmt.Errorf("%sSES__SNS__%s: %s", config.Prefix, field, rule))
	}
	errs = append(errs, sesInboundProblems(cfg)...)
	// A signed notification passes the age check until MaxAge plus the future skew
	// has passed. The purge runs on an interval, so it can delete an ID up to one
	// interval after the end of its period. The table of the IDs must keep each ID
	// for longer than all of that. If not, a replay of a signed message passes after
	// the purge (decision D10, finding R4).
	if cfg.SES.SNS.MaxAge > 0 {
		interval := cfg.Retention.ProviderNotifications.Interval
		if interval <= 0 {
			interval = retention.DefaultInterval
		}
		need := cfg.SES.SNS.MaxAge + snsadapter.MaxFutureSkew + interval
		if cfg.ProviderNotificationRetentionPeriod() <= need {
			errs = append(errs, fmt.Errorf("%sRETENTION__PROVIDER_NOTIFICATIONS__PERIOD: must be more than %sSES__SNS__MAX_AGE (%s) plus %s for the clock skew plus the purge interval (%s)",
				config.Prefix, config.Prefix, cfg.SES.SNS.MaxAge, snsadapter.MaxFutureSkew, interval))
		}
	}
	return errs
}

func sesTimeout(cfg config.Config) time.Duration {
	if cfg.SES.Timeout == 0 {
		return sesadapter.DefaultTimeout
	}
	return cfg.SES.Timeout
}

func buildSES(ctx context.Context, cfg config.Config, sec *secrets.Service, o options) (built, error) {
	c := sesConfig(cfg)
	if c.AccessKeyID != "" {
		key, err := sec.Get(ctx, cfg.SES.SecretAccessKeySecret)
		switch {
		case errors.Is(err, secrets.ErrNotFound):
			return built{}, fmt.Errorf("the secret %q does not exist: run the command \"email secrets put %s\" with the secret access key on the standard input",
				cfg.SES.SecretAccessKeySecret, cfg.SES.SecretAccessKeySecret)
		case err != nil:
			return built{}, fmt.Errorf("read the secret %q: %w", cfg.SES.SecretAccessKeySecret, err)
		}
		c.SecretAccessKey = string(key)
	}
	var sesOpts []sesadapter.Option
	var snsOpts []snsadapter.Option
	for _, v := range o.providerOpts["ses"] {
		if t, ok := v.(sesTestOptions); ok {
			sesOpts = append(sesOpts, t.ses...)
			snsOpts = append(snsOpts, t.sns...)
		}
	}
	sender, err := sesadapter.New(ctx, c, sesOpts...)
	if err != nil {
		return built{}, err
	}
	// The SNS adapter checks the envelope. The SES notification adapter decodes
	// the payload. The composition root joins them.
	decoder, err := snsadapter.New(snsConfig(cfg), sesnotify.New(sesnotify.WithInbound(cfg.SES.Inbound.S3Bucket, cfg.SES.Inbound.S3Prefix), sesnotify.WithInboundEnabled(cfg.Inbound.Enabled)), append([]snsadapter.Option{snsadapter.WithLogger(o.log)}, snsOpts...)...)
	if err != nil {
		return built{}, err
	}
	b := built{sender: sender, decoder: decoder}
	if cfg.SES.Inbound.S3Bucket != "" {
		b.content, err = s3content.New(ctx, s3Config(cfg, c))
		if err != nil {
			return built{}, err
		}
	}
	return b, nil
}

// s3Config makes the config of the S3 adapter. It uses the credentials and the
// insecure rule of the SES config. It has its own endpoint, because the SES
// endpoint is not an S3 endpoint (decision D23). c has the secret access key.
func s3Config(cfg config.Config, c sesadapter.Config) s3content.Config {
	i := cfg.SES.Inbound
	region := i.S3Region
	if region == "" {
		region = cfg.SES.Region
	}
	return s3content.Config{
		Bucket: i.S3Bucket, Prefix: i.S3Prefix, Region: region, AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey,
		Endpoint: i.S3Endpoint, AllowInsecure: c.AllowInsecure, Timeout: i.S3Timeout,
	}
}

// sesInboundProblems checks the S3 settings of SES receiving. A start with no
// bucket has no stored form, and the fetcher is nil. The check of the timeout
// against the process timeout runs also with no bucket (decision D15).
func sesInboundProblems(cfg config.Config) []error {
	var errs []error
	if cfg.SES.Inbound.S3Bucket != "" {
		for _, p := range s3Config(cfg, sesConfig(cfg)).Problems() {
			// The insecure flag is a setting of the SES section. The other fields are
			// settings of the inbound section.
			name := config.Prefix + "SES__INBOUND__" + p.Field
			if p.Field == s3content.FieldAllowInsecure {
				name = config.Prefix + "SES__ALLOW_INSECURE"
			}
			errs = append(errs, fmt.Errorf("%s: %s", name, p.Rule))
		}
	}
	if t := cfg.SES.Inbound.S3Timeout; t > 0 && t >= cfg.Inbound.ProcessTimeout {
		errs = append(errs, fmt.Errorf("%sSES__INBOUND__S3_TIMEOUT: must be less than %sINBOUND__PROCESS_TIMEOUT (%s)",
			config.Prefix, config.Prefix, cfg.Inbound.ProcessTimeout))
	}
	return errs
}
