package config_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/internal/config"
)

func setRequired(t *testing.T) {
	t.Helper()
	t.Setenv("EMAIL_DATABASE__URL", "postgres://u:p@localhost:5432/email?sslmode=disable")
	t.Setenv("EMAIL_DATABASE__NAME", "email")
	t.Setenv("EMAIL_VALKEY__ADDRESS", "localhost:6379")
	t.Setenv("EMAIL_VALKEY__KEY_PREFIX", "email")
	t.Setenv("EMAIL_AUTH__ISSUER", "https://id.example.com")
	t.Setenv("EMAIL_CLIENT__ID", "email")
	t.Setenv("EMAIL_CLIENT__KEY_ID", "k1")
	t.Setenv("EMAIL_CLIENT__PRIVATE_KEY", "pem")
	t.Setenv("EMAIL_CLIENT__ISSUER", "https://id.example.com")
	t.Setenv("EMAIL_IDENTITY__URL", "https://id.example.com")
	t.Setenv("EMAIL_EVENTS__URL", "https://events.example.com")
	t.Setenv("EMAIL_DATABASE__MAX_CONNS", "14")
	t.Setenv("EMAIL_PROVIDER", "smtp")
	t.Setenv("EMAIL_SMTP__HOST", "mail.example.com")
	t.Setenv("EMAIL_SECRETS__MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("EMAIL_SECRETS__MASTER_KEY_ID", "k1")
}

// U7: a bad value gives an error that names the variable. The audience is
// the constant email, with or without the audience variables.
func TestU7_Config(t *testing.T) {
	setRequired(t)

	cases := []struct{ name, value string }{
		{"EMAIL_AUDIT__REFUSED_LIMIT_PER_MINUTE", "0"},
		{"EMAIL_AUDIT__REFUSED_LIMIT_PER_MINUTE", "10001"},
		{"EMAIL_DATABASE__MAX_CONNS", "4"},
		{"EMAIL_DATABASE__MAX_CONNS", "8"},
		{"EMAIL_DATABASE__MAX_CONNS", "9"},
		{"EMAIL_AUTH__INTROSPECT__CACHE_TTL", "120s"},
		{"EMAIL_AUTH__INTROSPECT__CACHE_TTL", "500ms"},
		{"EMAIL_RETENTION__OUTBOX__INTERVAL", "10s"},
		{"EMAIL_RETENTION__AUDIT_STREAM__BATCH_SIZE", "0"},
		{"EMAIL_HTTP__TRUSTED_PROXIES", "not-a-prefix"},
	}
	for _, tc := range cases {
		t.Run(tc.name+"="+tc.value, func(t *testing.T) {
			setRequired(t)
			t.Setenv(tc.name, tc.value)
			_, err := config.Load()
			// A retention error names the group of the variables with a wildcard.
			want := tc.name[len(config.Prefix):]
			if strings.HasPrefix(want, "RETENTION__") {
				want = want[:strings.LastIndex(want, "__")] + "__*"
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("error = %v, want the variable %s", err, tc.name)
			}
		})
	}

	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Auth.JWT().Audience != "email" || cfg.Auth.IntrospectConfig().Audience != "email" {
		t.Fatalf("audiences = %q and %q", cfg.Auth.JWT().Audience, cfg.Auth.IntrospectConfig().Audience)
	}
	if cfg.Database.MaxConns < config.MinMaxConns {
		t.Fatalf("the default pool size = %d, want %d or more", cfg.Database.MaxConns, config.MinMaxConns)
	}
	if cfg.Audit.RefusedLimitPerMinute != 60 || cfg.Auth.Introspect.CacheTTL != 30*time.Second {
		t.Fatalf("defaults: refused limit = %d, cache = %s", cfg.Audit.RefusedLimitPerMinute, cfg.Auth.Introspect.CacheTTL)
	}
	if cfg.Auth.IntrospectConfig().Issuer != "https://id.example.com" {
		t.Fatalf("the introspection issuer defaults to the JWT issuer, got %q", cfg.Auth.IntrospectConfig().Issuer)
	}

	// The variables for the audiences have no effect.
	t.Setenv("EMAIL_AUTH__AUDIENCE", "identity")
	t.Setenv("EMAIL_AUTH__INTROSPECT__AUDIENCE", "identity")
	cfg, err = config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Auth.JWT().Audience != "email" || cfg.Auth.IntrospectConfig().Audience != "email" {
		t.Fatalf("audiences = %q and %q, want email", cfg.Auth.JWT().Audience, cfg.Auth.IntrospectConfig().Audience)
	}
}

func TestIntrospectOverrides(t *testing.T) {
	setRequired(t)
	t.Setenv("EMAIL_AUTH__INTROSPECT__ISSUER", "https://other.example.com")
	t.Setenv("EMAIL_AUTH__INTROSPECT__URL", "https://identity.internal/oauth/introspect")
	t.Setenv("EMAIL_AUTH__INTROSPECT__CACHE_TTL", "60s")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	ic := cfg.Auth.IntrospectConfig()
	if ic.Issuer != "https://other.example.com" || ic.IntrospectURL != "https://identity.internal/oauth/introspect" || ic.CacheTTL != time.Minute {
		t.Fatalf("introspect config = %+v", ic)
	}
}

func TestMissingVariable(t *testing.T) {
	setRequired(t)
	if err := os.Unsetenv("EMAIL_AUTH__ISSUER"); err != nil {
		t.Fatal(err)
	}
	_, err := config.Load()
	if err == nil || !strings.Contains(err.Error(), "AUTH__ISSUER") {
		t.Fatalf("error = %v", err)
	}
}

func TestMissingEventsURL(t *testing.T) {
	setRequired(t)
	if err := os.Unsetenv("EMAIL_EVENTS__URL"); err != nil {
		t.Fatal(err)
	}
	_, err := config.Load()
	if err == nil || !strings.Contains(err.Error(), "EVENTS__URL") {
		t.Fatalf("error = %v", err)
	}
}
