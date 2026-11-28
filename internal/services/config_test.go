package services_test

import (
	"os"
	"strings"
	"testing"

	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/ports/mailsender"
	"github.com/techorionai/constellation-email/internal/services"
)

//nolint:gosec // The values are throwaway test values.
func setRequired(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"EMAIL_DATABASE__URL": "postgres://u:p@localhost:5432/email?sslmode=disable", "EMAIL_DATABASE__NAME": "email",
		"EMAIL_DATABASE__MAX_CONNS": "14", "EMAIL_VALKEY__ADDRESS": "localhost:6379", "EMAIL_VALKEY__KEY_PREFIX": "email",
		"EMAIL_AUTH__ISSUER": "https://id.example.com", "EMAIL_CLIENT__ID": "email", "EMAIL_CLIENT__KEY_ID": "k1",
		"EMAIL_CLIENT__PRIVATE_KEY": "pem", "EMAIL_CLIENT__ISSUER": "https://id.example.com",
		"EMAIL_IDENTITY__URL": "https://id.example.com", "EMAIL_EVENTS__URL": "https://events.example.com",
		"EMAIL_PROVIDER": "smtp", "EMAIL_SMTP__HOST": "mail.example.com",
		"EMAIL_SECRETS__MASTER_KEY": "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=", "EMAIL_SECRETS__MASTER_KEY_ID": "k1",
	} {
		t.Setenv(k, v)
	}
}

// U14: the checks of the provider and of the worker before any connection. Each
// error names the variable.
func TestU14_ConfigChecks(t *testing.T) {
	setRequired(t)
	if _, err := config.Load(); err != nil {
		t.Fatalf("a valid config: %v", err)
	}
	cases := []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"unknown provider", map[string]string{"EMAIL_PROVIDER": "mailgun"}, []string{"EMAIL_PROVIDER", "smtp"}},
		{"smtp with no host", map[string]string{"EMAIL_SMTP__HOST": ""}, []string{"EMAIL_SMTP__HOST"}},
		{"TLS none with no allow flag", map[string]string{"EMAIL_SMTP__TLS": "none"}, []string{"EMAIL_SMTP__ALLOW_INSECURE"}},
		{"unknown TLS mode", map[string]string{"EMAIL_SMTP__TLS": "ssl3"}, []string{"EMAIL_SMTP__TLS"}},
		{"auth with TLS none", map[string]string{"EMAIL_SMTP__TLS": "none", "EMAIL_SMTP__ALLOW_INSECURE": "true", "EMAIL_SMTP__USERNAME": "u"}, []string{"EMAIL_SMTP__USERNAME"}},
		{"lease shorter than the timeout", map[string]string{"EMAIL_WORKER__LEASE": "20s"}, []string{"EMAIL_WORKER__LEASE"}},
		{"timeout of 0 uses the default of 30s, so a lease of 20s is too short", map[string]string{"EMAIL_SMTP__TIMEOUT": "0s", "EMAIL_WORKER__LEASE": "20s"}, []string{"EMAIL_WORKER__LEASE"}},
		{"max age equal to the retention period", map[string]string{"EMAIL_WORKER__MAX_AGE": "24h"}, []string{"EMAIL_WORKER__MAX_AGE", "RETENTION__MESSAGES__PERIOD"}},
		{"max age of 30 minutes", map[string]string{"EMAIL_WORKER__MAX_AGE": "30m"}, []string{"EMAIL_WORKER__MAX_AGE"}},
		{"pool too small for the workers", map[string]string{"EMAIL_DATABASE__MAX_CONNS": "12"}, []string{"EMAIL_DATABASE__MAX_CONNS"}},
		{"concurrency of 0", map[string]string{"EMAIL_WORKER__CONCURRENCY": "0"}, []string{"EMAIL_WORKER__CONCURRENCY"}},
		{"21 attempts", map[string]string{"EMAIL_WORKER__RETRY__ATTEMPTS": "21"}, []string{"EMAIL_WORKER__RETRY__ATTEMPTS"}},
		{"timeout of 200 seconds", map[string]string{"EMAIL_SMTP__TIMEOUT": "200s"}, []string{"EMAIL_SMTP__TIMEOUT"}},
		{"message size of 1 MiB", map[string]string{"EMAIL_SMTP__MAX_MESSAGE_BYTES": "1048576"}, []string{"EMAIL_SMTP__MAX_MESSAGE_BYTES"}},
		{"retention of the messages", map[string]string{"EMAIL_RETENTION__MESSAGES__INTERVAL": "10s"}, []string{"RETENTION__MESSAGES__*"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setRequired(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := config.Load()
			if err == nil {
				err = services.ValidateConfig(cfg)
			}
			if err == nil {
				t.Fatal("the config must fail")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("the error does not name %q: %v", w, err)
				}
			}
		})
	}
	// A longer retention period lets a longer age.
	setRequired(t)
	t.Setenv("EMAIL_WORKER__MAX_AGE", "24h")
	t.Setenv("EMAIL_RETENTION__MESSAGES__PERIOD", "48h")
	cfg, err := config.Load()
	if err == nil {
		err = services.ValidateConfig(cfg)
	}
	if err != nil {
		t.Fatalf("a max age of 24h with a retention period of 48h: %v", err)
	}
}

func TestMissingProviderVariable(t *testing.T) {
	setRequired(t)
	if err := os.Unsetenv("EMAIL_PROVIDER"); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "PROVIDER") {
		t.Fatalf("error = %v", err)
	}
}

// D27: the start fails for a provider that cannot send each valid message.
func TestCheckProviderLimits(t *testing.T) {
	for name, c := range map[string]mailsender.Capabilities{
		"10 recipients": {MaxRecipients: 10, MaxMessageBytes: 10 << 20},
		"1 MiB":         {MaxRecipients: 50, MaxMessageBytes: 1 << 20},
	} {
		err := services.CheckProviderLimits(c)
		if err == nil || !strings.Contains(err.Error(), "provider limits") {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	if err := services.CheckProviderLimits(mailsender.Capabilities{MaxRecipients: 50, MaxMessageBytes: 4 << 20}); err != nil {
		t.Errorf("the minimum limits: %v", err)
	}
}
