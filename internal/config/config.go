// Package config holds the configuration of the email service. The values
// come from environment variables with the prefix EMAIL_.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"github.com/techorionai/constellation-platform-go/auth/clientcred"
	"github.com/techorionai/constellation-platform-go/auth/introspect"
	"github.com/techorionai/constellation-platform-go/auth/jwt"
	"github.com/techorionai/constellation-platform-go/clientinfo"
	"github.com/techorionai/constellation-platform-go/clients/events"
	"github.com/techorionai/constellation-platform-go/clients/identity"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	clientvk "github.com/techorionai/constellation-platform-go/clients/valkey"
	platformconfig "github.com/techorionai/constellation-platform-go/config"
	"github.com/techorionai/constellation-platform-go/health"
	"github.com/techorionai/constellation-platform-go/retention"
	"github.com/techorionai/constellation-platform-go/secrets"
)

// Prefix is the prefix of all environment variables of the service.
const Prefix = "EMAIL_"

// Audience is the audience of the access tokens and of the API tokens that the
// service accepts. The operator cannot change it.
const Audience = "email"

// Limits of the pool, of the refused limit, and of the introspection cache.
const (
	// MinMaxConns is the smallest pool size. The migrations take 2
	// connections, each retention tick takes 2, the two relays take 1 each,
	// and each send worker of the send queue takes 1.
	MinMaxConns = 10
	// MaxRefusedLimitPerMinute is the largest refused limit.
	MaxRefusedLimitPerMinute = 10000
	// DefaultRefusedLimitPerMinute is the default refused limit.
	DefaultRefusedLimitPerMinute = 60
	// MinIntrospectCacheTTL and MaxIntrospectCacheTTL are the limits of the
	// cache time of an active API token (VISION section 6.3.1).
	MinIntrospectCacheTTL = time.Second
	MaxIntrospectCacheTTL = 60 * time.Second
)

// Default periods of the retention jobs.
const (
	// DefaultEventRetentionPeriod is the default period of the outbox and of
	// the event stream.
	DefaultEventRetentionPeriod = 72 * time.Hour
	// DefaultAuditRetentionPeriod is the default period of the audit outbox
	// and of the audit stream.
	DefaultAuditRetentionPeriod = 7 * 24 * time.Hour
	// DefaultMessageRetentionPeriod is the default period of the messages and of
	// the idempotency keys (VISION section 15).
	DefaultMessageRetentionPeriod = 24 * time.Hour
	// DefaultProviderNotificationRetentionPeriod is the default period of the
	// IDs of the provider notifications (decision D10).
	DefaultProviderNotificationRetentionPeriod = 72 * time.Hour
	// DefaultInboundMessageRetentionPeriod is the default period of the inbound
	// messages (VISION section 15).
	DefaultInboundMessageRetentionPeriod = 72 * time.Hour
)

// HTTP is the config of the public listener.
type HTTP struct {
	Addr string `env:"ADDR" envDefault:":8080"`
	// TrustedProxies is a comma list of CIDR prefixes of the own reverse
	// proxies. The default is empty, so the service ignores X-Forwarded-For.
	TrustedProxies string `env:"TRUSTED_PROXIES"`
}

// TrustedProxyPrefixes parses TrustedProxies.
func (h HTTP) TrustedProxyPrefixes() ([]netip.Prefix, error) {
	cfg, err := clientinfo.ParseTrustedProxies(strings.TrimSpace(h.TrustedProxies))
	if err != nil {
		return nil, err
	}
	return cfg.TrustedProxies, nil
}

// Retention is the config of the retention jobs. A job with no period uses the
// default period of its kind.
type Retention struct {
	Outbox          retention.Config `envPrefix:"OUTBOX__"`
	EventStream     retention.Config `envPrefix:"EVENT_STREAM__"`
	AuditOutbox     retention.Config `envPrefix:"AUDIT_OUTBOX__"`
	AuditStream     retention.Config `envPrefix:"AUDIT_STREAM__"`
	Messages        retention.Config `envPrefix:"MESSAGES__"`
	IdempotencyKeys retention.Config `envPrefix:"IDEMPOTENCY_KEYS__"`
	// ProviderNotifications is the job that deletes the IDs of the provider
	// notifications.
	ProviderNotifications retention.Config `envPrefix:"PROVIDER_NOTIFICATIONS__"`
	// InboundMessages is the job that deletes the inbound messages.
	InboundMessages retention.Config `envPrefix:"INBOUND_MESSAGES__"`
}

// Audit is the config of the audit entries.
type Audit struct {
	// RefusedLimitPerMinute is the maximum number of entries of refused
	// requests for each principal in one minute.
	RefusedLimitPerMinute int `env:"REFUSED_LIMIT_PER_MINUTE" envDefault:"60"`
}

// Introspect is the config of the verifier of personal API tokens. It has the
// fields of auth/introspect.Config except Audience. The audience is the
// constant Audience. The issuer is optional: an empty value means the issuer
// of the JWT verifier.
type Introspect struct {
	Issuer            string        `env:"ISSUER"`
	IntrospectURL     string        `env:"URL"`
	CacheTTL          time.Duration `env:"CACHE_TTL" envDefault:"30s"`
	InactiveTTL       time.Duration `env:"INACTIVE_TTL" envDefault:"5s"`
	CacheSize         int           `env:"CACHE_SIZE" envDefault:"10000"`
	InactiveCacheSize int           `env:"INACTIVE_CACHE_SIZE" envDefault:"1000"`
	MaxConcurrent     int           `env:"MAX_CONCURRENT" envDefault:"16"`
	MaxCallsPerSecond int           `env:"MAX_CALLS_PER_SECOND" envDefault:"20"`
	HTTPTimeout       time.Duration `env:"HTTP_TIMEOUT" envDefault:"5s"`
	AllowInsecureHTTP bool          `env:"ALLOW_INSECURE_HTTP" envDefault:"false"`
	// Revocation is the config of the listener that removes the cached result of
	// a revoked API token. It reads the event stream of the identity service.
	Revocation introspect.RevocationConfig `envPrefix:"REVOCATION__"`
}

// Auth is the config of the token verifiers. It has the fields of
// auth/jwt.Config except Audience, and the config of the introspection. The
// audience is the constant Audience.
type Auth struct {
	Issuer             string        `env:"ISSUER,required"`
	JWKSURL            string        `env:"JWKS_URL"`
	RefreshInterval    time.Duration `env:"REFRESH_INTERVAL" envDefault:"10m"`
	MinRefetchInterval time.Duration `env:"MIN_REFETCH_INTERVAL" envDefault:"30s"`
	Leeway             time.Duration `env:"LEEWAY" envDefault:"30s"`
	HTTPTimeout        time.Duration `env:"HTTP_TIMEOUT" envDefault:"5s"`
	AllowInsecureHTTP  bool          `env:"ALLOW_INSECURE_HTTP" envDefault:"false"`
	Introspect         Introspect    `envPrefix:"INTROSPECT__"`
}

// JWT returns the config of the JWT verifier, with the audience of the service.
func (a Auth) JWT() jwt.Config {
	return jwt.Config{
		Issuer:             a.Issuer,
		Audience:           Audience,
		JWKSURL:            a.JWKSURL,
		RefreshInterval:    a.RefreshInterval,
		MinRefetchInterval: a.MinRefetchInterval,
		Leeway:             a.Leeway,
		HTTPTimeout:        a.HTTPTimeout,
		AllowInsecureHTTP:  a.AllowInsecureHTTP,
	}
}

// IntrospectConfig returns the config of the introspection verifier, with the
// audience of the service.
func (a Auth) IntrospectConfig() introspect.Config {
	i := a.Introspect
	issuer := i.Issuer
	if issuer == "" {
		issuer = a.Issuer
	}
	return introspect.Config{
		Issuer:            issuer,
		IntrospectURL:     i.IntrospectURL,
		Audience:          Audience,
		CacheTTL:          i.CacheTTL,
		InactiveTTL:       i.InactiveTTL,
		CacheSize:         i.CacheSize,
		InactiveCacheSize: i.InactiveCacheSize,
		MaxConcurrent:     i.MaxConcurrent,
		MaxCallsPerSecond: i.MaxCallsPerSecond,
		HTTPTimeout:       i.HTTPTimeout,
		AllowInsecureHTTP: i.AllowInsecureHTTP,
	}
}

// Config is the configuration of the service.
type Config struct {
	LogLevel  slog.Level        `env:"LOG_LEVEL" envDefault:"INFO"`
	HTTP      HTTP              `envPrefix:"HTTP__"`
	Admin     health.Config     `envPrefix:"ADMIN__"`
	Database  clientpg.Config   `envPrefix:"DATABASE__"`
	Valkey    clientvk.Config   `envPrefix:"VALKEY__"`
	Auth      Auth              `envPrefix:"AUTH__"`
	Client    clientcred.Config `envPrefix:"CLIENT__"`
	Identity  identity.Config   `envPrefix:"IDENTITY__"`
	Events    events.Config     `envPrefix:"EVENTS__"`
	Audit     Audit             `envPrefix:"AUDIT__"`
	Retention Retention         `envPrefix:"RETENTION__"`
	Provider  string            `env:"PROVIDER,required"`
	SMTP      SMTP              `envPrefix:"SMTP__"`
	SES       SES               `envPrefix:"SES__"`
	Inbound   Inbound           `envPrefix:"INBOUND__"`
	Secrets   secrets.Config    `envPrefix:"SECRETS__"`
	Worker    Worker            `envPrefix:"WORKER__"`
}

// Load reads the environment and checks the values.
func Load() (Config, error) {
	var cfg Config
	if err := platformconfig.Load(Prefix, &cfg); err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate checks the values that the loader cannot check.
func (c Config) Validate() error {
	var errs []error
	if _, err := c.HTTP.TrustedProxyPrefixes(); err != nil {
		errs = append(errs, fmt.Errorf("%sHTTP__TRUSTED_PROXIES: %w", Prefix, err))
	}
	need := MinMaxConns + c.Worker.Concurrency
	if c.Inbound.Enabled {
		need += c.Inbound.Concurrency
	}
	if c.Worker.Concurrency >= MinConcurrency && int(c.Database.MaxConns) < need {
		errs = append(errs, fmt.Errorf("%sDATABASE__MAX_CONNS: must be %d or more (%d plus the number of send workers and of inbound processors)", Prefix, need, MinMaxConns))
	} else if c.Database.MaxConns < MinMaxConns {
		errs = append(errs, fmt.Errorf("%sDATABASE__MAX_CONNS: must be %d or more", Prefix, MinMaxConns))
	}
	errs = append(errs, c.Worker.validate()...)
	errs = append(errs, c.validateInbound()...)
	if c.Worker.MaxAge >= MinMaxAge && c.Worker.MaxAge >= c.MessageRetentionPeriod() {
		errs = append(errs, fmt.Errorf("%sWORKER__MAX_AGE: must be less than %sRETENTION__MESSAGES__PERIOD (%s)", Prefix, Prefix, c.MessageRetentionPeriod()))
	}
	if c.Audit.RefusedLimitPerMinute < 1 || c.Audit.RefusedLimitPerMinute > MaxRefusedLimitPerMinute {
		errs = append(errs, fmt.Errorf("%sAUDIT__REFUSED_LIMIT_PER_MINUTE: must be from 1 to %d", Prefix, MaxRefusedLimitPerMinute))
	}
	if ttl := c.Auth.Introspect.CacheTTL; ttl < MinIntrospectCacheTTL || ttl > MaxIntrospectCacheTTL {
		errs = append(errs, fmt.Errorf("%sAUTH__INTROSPECT__CACHE_TTL: must be from %s to %s", Prefix, MinIntrospectCacheTTL, MaxIntrospectCacheTTL))
	}
	if err := c.Auth.Introspect.Revocation.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("%sAUTH__INTROSPECT__REVOCATION__POLL_INTERVAL: %w", Prefix, err))
	}
	for _, j := range []struct {
		name string
		cfg  retention.Config
	}{
		{"OUTBOX", c.Retention.Outbox},
		{"EVENT_STREAM", c.Retention.EventStream},
		{"AUDIT_OUTBOX", c.Retention.AuditOutbox},
		{"AUDIT_STREAM", c.Retention.AuditStream},
		{"MESSAGES", c.Retention.Messages},
		{"IDEMPOTENCY_KEYS", c.Retention.IdempotencyKeys},
		{"PROVIDER_NOTIFICATIONS", c.Retention.ProviderNotifications},
		{"INBOUND_MESSAGES", c.Retention.InboundMessages},
	} {
		if err := j.cfg.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("%sRETENTION__%s__*: %w", Prefix, j.name, err))
		}
	}
	return errors.Join(errs...)
}

// SMTP is the config of the SMTP provider. The service reads it only when
// EMAIL_PROVIDER is smtp.
type SMTP struct {
	Host string `env:"HOST"`
	Port int    `env:"PORT" envDefault:"587"`
	// TLS is starttls, implicit, or none. The value none needs AllowInsecure.
	TLS           string `env:"TLS" envDefault:"starttls"`
	AllowInsecure bool   `env:"ALLOW_INSECURE" envDefault:"false"`
	// Username is empty for no authentication.
	Username string `env:"USERNAME"`
	// PasswordSecret is the name of the secret with the password.
	PasswordSecret  string        `env:"PASSWORD_SECRET" envDefault:"smtp/password"`
	HeloName        string        `env:"HELO_NAME"`
	CAFile          string        `env:"CA_FILE"`
	Timeout         time.Duration `env:"TIMEOUT" envDefault:"30s"`
	MaxMessageBytes int           `env:"MAX_MESSAGE_BYTES" envDefault:"10485760"`
}

// SES is the config of the AWS SES provider. The service reads it only when
// EMAIL_PROVIDER is ses.
type SES struct {
	Region string `env:"REGION"`
	// ConfigurationSet is optional. Event publishing needs it.
	ConfigurationSet string `env:"CONFIGURATION_SET"`
	// AccessKeyID is empty to use the default AWS chain (environment, container
	// role, instance role). Else SecretAccessKeySecret is the name of the secret
	// with the secret access key.
	AccessKeyID           string `env:"ACCESS_KEY_ID"`
	SecretAccessKeySecret string `env:"SECRET_ACCESS_KEY_SECRET" envDefault:"ses/secret-access-key"`
	// Endpoint is for emulators. It must be https unless AllowInsecure is true.
	Endpoint        string        `env:"ENDPOINT"`
	AllowInsecure   bool          `env:"ALLOW_INSECURE" envDefault:"false"`
	Timeout         time.Duration `env:"TIMEOUT" envDefault:"30s"`
	MaxMessageBytes int           `env:"MAX_MESSAGE_BYTES" envDefault:"10485760"`
	SNS             SESSNS        `envPrefix:"SNS__"`
	// Inbound is the config of the received messages of SES. It is read only when
	// EMAIL_PROVIDER is ses.
	Inbound SESInbound `envPrefix:"INBOUND__"`
}

// SESSNS is the config of the SNS topic of the SES notifications.
type SESSNS struct {
	// TopicARNs is a comma list of the topics that the service accepts.
	TopicARNs []string `env:"TOPIC_ARNS" envSeparator:","`
	// MaxAge is the largest age of a notification. It must be less than the
	// retention period of the notification IDs.
	MaxAge time.Duration `env:"MAX_AGE" envDefault:"1h"`
}

// ProviderNotificationRetentionPeriod returns the period of the retention job of
// the IDs of the provider notifications.
func (c Config) ProviderNotificationRetentionPeriod() time.Duration {
	if p := c.Retention.ProviderNotifications.Period; p > 0 {
		return p
	}
	return DefaultProviderNotificationRetentionPeriod
}

// WorkerRetry is the retry rule of the send worker.
type WorkerRetry struct {
	Base     time.Duration `env:"BASE" envDefault:"30s"`
	Max      time.Duration `env:"MAX" envDefault:"30m"`
	Attempts int           `env:"ATTEMPTS" envDefault:"8"`
}

// Worker is the config of the send workers.
type Worker struct {
	Concurrency       int           `env:"CONCURRENCY" envDefault:"4"`
	PollInterval      time.Duration `env:"POLL_INTERVAL" envDefault:"1s"`
	Lease             time.Duration `env:"LEASE" envDefault:"2m"`
	ReconcileInterval time.Duration `env:"RECONCILE_INTERVAL" envDefault:"1m"`
	MaxAge            time.Duration `env:"MAX_AGE" envDefault:"12h"`
	Retry             WorkerRetry   `envPrefix:"RETRY__"`
}

// Limits of the worker config.
const (
	MinConcurrency = 1
	MaxConcurrency = 64
	MinMaxAge      = time.Hour
	MaxAttempts    = 20
	// LeaseMargin is the time that the lease has to be longer than the time
	// limit of a provider call.
	LeaseMargin = 30 * time.Second
)

// MessageRetentionPeriod returns the period of the retention job of the
// messages.
func (c Config) MessageRetentionPeriod() time.Duration {
	if p := c.Retention.Messages.Period; p > 0 {
		return p
	}
	return DefaultMessageRetentionPeriod
}

func (w Worker) validate() []error {
	var errs []error
	bad := func(name, rule string) { errs = append(errs, fmt.Errorf("%sWORKER__%s: %s", Prefix, name, rule)) }
	if w.Concurrency < MinConcurrency || w.Concurrency > MaxConcurrency {
		bad("CONCURRENCY", fmt.Sprintf("must be from %d to %d", MinConcurrency, MaxConcurrency))
	}
	if w.PollInterval < 10*time.Millisecond || w.PollInterval > time.Minute {
		bad("POLL_INTERVAL", "must be from 10ms to 1m")
	}
	if w.ReconcileInterval < time.Second || w.ReconcileInterval > time.Hour {
		bad("RECONCILE_INTERVAL", "must be from 1s to 1h")
	}
	if w.Lease < time.Second {
		bad("LEASE", "must be 1s or more")
	}
	if w.MaxAge < MinMaxAge {
		bad("MAX_AGE", "must be 1h or more")
	}
	if w.Retry.Base <= 0 || w.Retry.Max < w.Retry.Base {
		errs = append(errs, fmt.Errorf("%sWORKER__RETRY__BASE and %sWORKER__RETRY__MAX: base must be more than 0 and max must not be less than base", Prefix, Prefix))
	}
	if w.Retry.Attempts < 1 || w.Retry.Attempts > MaxAttempts {
		bad("RETRY__ATTEMPTS", fmt.Sprintf("must be from 1 to %d", MaxAttempts))
	}
	return errs
}

// SecretsCLI is the config of the secrets subcommands of the binary. The
// subcommands need the database and the master keys only.
type SecretsCLI struct {
	LogLevel slog.Level      `env:"LOG_LEVEL" envDefault:"INFO"`
	Database clientpg.Config `envPrefix:"DATABASE__"`
	Secrets  secrets.Config  `envPrefix:"SECRETS__"`
}

// LoadSecretsCLI reads the environment for the secrets subcommands.
func LoadSecretsCLI() (SecretsCLI, error) {
	var cfg SecretsCLI
	if err := platformconfig.Load(Prefix, &cfg); err != nil {
		return SecretsCLI{}, err
	}
	return cfg, nil
}

// SenderRulesCLI is the config of the sender-rules subcommands of the binary.
// The subcommands need the database only.
type SenderRulesCLI struct {
	LogLevel slog.Level      `env:"LOG_LEVEL" envDefault:"INFO"`
	Database clientpg.Config `envPrefix:"DATABASE__"`
}

// LoadSenderRulesCLI reads the environment for the sender-rules subcommands.
func LoadSenderRulesCLI() (SenderRulesCLI, error) {
	var cfg SenderRulesCLI
	if err := platformconfig.Load(Prefix, &cfg); err != nil {
		return SenderRulesCLI{}, err
	}
	return cfg, nil
}
