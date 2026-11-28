package services

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/techorionai/constellation-platform-go/secrets"

	sesadapter "github.com/techorionai/constellation-email/internal/adapters/ses"
	"github.com/techorionai/constellation-email/internal/adapters/sesnotify"
	smtpadapter "github.com/techorionai/constellation-email/internal/adapters/smtp"
	snsadapter "github.com/techorionai/constellation-email/internal/adapters/sns"
	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/mailsender"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
)

// Minimum limits of a provider (decision D27). The contract permits 50
// recipients and a body of 2 MiB. The MIME encoding makes the message larger.
const (
	minProviderRecipients = domain.MaxRecipients
	minProviderBytes      = 4 << 20
)

// provider describes one provider adapter. A new provider is a new adapter, a
// new entry in the map providers, and a new config section. The domain, the
// ports, the application layer, and the handlers do not change (decision D6).
type provider struct {
	// problems checks the config section of the provider. Each error names the
	// variable.
	problems func(cfg config.Config) []error
	// timeout is the time limit of one call of the provider. The lease of the
	// queue must be longer.
	timeout func(cfg config.Config) time.Duration
	// build makes the sender and the decoder of the delivery notifications. It can
	// read secrets. The decoder is nil for a provider with no notifications.
	build func(ctx context.Context, cfg config.Config, sec *secrets.Service, o options) (built, error)
}

// built is the result of the build of a provider.
type built struct {
	sender  mailsender.Sender
	decoder providernotices.Decoder
}

// providers maps the value of EMAIL_PROVIDER to the provider. This map is the
// only place that selects a provider.
var providers = map[string]provider{
	"smtp": {problems: smtpProblems, timeout: smtpTimeout, build: buildSMTP},
	"ses":  {problems: sesProblems, timeout: sesTimeout, build: buildSES},
}

// providerNames returns the permitted values of EMAIL_PROVIDER, sorted.
func providerNames() []string {
	names := make([]string, 0, len(providers))
	for name := range providers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func smtpConfig(cfg config.Config) smtpadapter.Config {
	s := cfg.SMTP
	return smtpadapter.Config{
		Host: s.Host, Port: s.Port, TLS: s.TLS, Username: s.Username, HeloName: s.HeloName, CAFile: s.CAFile,
		Timeout: s.Timeout, MaxMessageBytes: s.MaxMessageBytes, AllowInsecure: s.AllowInsecure,
	}
}

func smtpProblems(cfg config.Config) []error {
	var errs []error
	for _, p := range smtpConfig(cfg).Problems() {
		errs = append(errs, fmt.Errorf("%sSMTP__%s: %s", config.Prefix, p.Field, p.Rule))
	}
	if cfg.SMTP.Username != "" && cfg.SMTP.PasswordSecret == "" {
		errs = append(errs, fmt.Errorf("%sSMTP__PASSWORD_SECRET: is required when a user name is set", config.Prefix))
	}
	return errs
}

// smtpTimeout is the time limit of one send. The adapter uses its default for 0,
// so the lease check must use the same value.
func smtpTimeout(cfg config.Config) time.Duration {
	if cfg.SMTP.Timeout == 0 {
		return smtpadapter.DefaultTimeout
	}
	return cfg.SMTP.Timeout
}

func buildSMTP(ctx context.Context, cfg config.Config, sec *secrets.Service, _ options) (built, error) {
	s, err := newSMTP(ctx, cfg, sec)
	return built{sender: s}, err
}

func newSMTP(ctx context.Context, cfg config.Config, sec *secrets.Service) (mailsender.Sender, error) {
	c := smtpConfig(cfg)
	if c.Username != "" {
		pw, err := sec.Get(ctx, cfg.SMTP.PasswordSecret)
		switch {
		case errors.Is(err, secrets.ErrNotFound):
			return nil, fmt.Errorf("the secret %q does not exist: run the command \"email secrets put %s\" with the password on the standard input",
				cfg.SMTP.PasswordSecret, cfg.SMTP.PasswordSecret)
		case err != nil:
			return nil, fmt.Errorf("read the secret %q: %w", cfg.SMTP.PasswordSecret, err)
		}
		c.Password = string(pw)
	}
	return smtpadapter.New(c)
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
	// A notification that is older than MaxAge fails the age check, so the table
	// of the IDs must keep each ID for longer than that (decision D10).
	if cfg.SES.SNS.MaxAge > 0 && cfg.ProviderNotificationRetentionPeriod() <= cfg.SES.SNS.MaxAge {
		errs = append(errs, fmt.Errorf("%sRETENTION__PROVIDER_NOTIFICATIONS__PERIOD: must be more than %sSES__SNS__MAX_AGE (%s)",
			config.Prefix, config.Prefix, cfg.SES.SNS.MaxAge))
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
	sender, err := sesadapter.New(ctx, c, o.sesOpts...)
	if err != nil {
		return built{}, err
	}
	// The SNS adapter checks the envelope. The SES notification adapter decodes
	// the payload. The composition root joins them.
	decoder, err := snsadapter.New(snsConfig(cfg), sesnotify.New(), append([]snsadapter.Option{snsadapter.WithLogger(o.log)}, o.snsOpts...)...)
	if err != nil {
		return built{}, err
	}
	return built{sender: sender, decoder: decoder}, nil
}

// ValidateConfig checks the config before any connection: the generic rules of
// the config, the value of EMAIL_PROVIDER, the section of the provider, and the
// lease of the queue against the time limit of the provider. Each error names the
// variable.
func ValidateConfig(cfg config.Config) error {
	var errs []error
	if err := cfg.Validate(); err != nil {
		errs = append(errs, err)
	}
	p, ok := providers[cfg.Provider]
	if !ok {
		errs = append(errs, fmt.Errorf("%sPROVIDER: %q is not a provider, the permitted values are %s",
			config.Prefix, cfg.Provider, strings.Join(providerNames(), ", ")))
		return errors.Join(errs...)
	}
	errs = append(errs, p.problems(cfg)...)
	if limit := p.timeout(cfg); cfg.Worker.Lease <= limit+config.LeaseMargin {
		errs = append(errs, fmt.Errorf("%sWORKER__LEASE: must be more than the time limit of the provider (%s) plus %s",
			config.Prefix, limit, config.LeaseMargin))
	}
	return errors.Join(errs...)
}

// CheckProviderLimits checks that the provider can send each valid message:
// 50 recipients and 4 MiB (decision D27).
func CheckProviderLimits(c mailsender.Capabilities) error {
	if c.MaxRecipients < minProviderRecipients || c.MaxMessageBytes < minProviderBytes {
		return fmt.Errorf("the provider limits are too low: it must send to %d recipients (it has %d) and send %d bytes (it has %d)",
			minProviderRecipients, c.MaxRecipients, minProviderBytes, c.MaxMessageBytes)
	}
	return nil
}
