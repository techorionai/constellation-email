package services_test

import (
	"strings"
	"testing"

	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/services"
)

const testTopic = "arn:aws:sns:us-east-1:123456789012:email-notifications"

func setSES(t *testing.T) {
	t.Helper()
	setRequired(t)
	for k, v := range map[string]string{
		"EMAIL_PROVIDER": "ses", "EMAIL_SMTP__HOST": "", "EMAIL_SES__REGION": "us-east-1", "EMAIL_SES__SNS__TOPIC_ARNS": testTopic,
	} {
		t.Setenv(k, v)
	}
}

func loadAndValidate() error {
	cfg, err := config.Load()
	if err == nil {
		err = services.ValidateConfig(cfg)
	}
	return err
}

// U11: the checks of the provider ses. Each error names the variable. The SMTP
// provider reads no EMAIL_SES__ value, and the provider ses reads no
// EMAIL_SMTP__ value.
func TestU11_SESConfigChecks(t *testing.T) {
	setSES(t)
	if err := loadAndValidate(); err != nil {
		t.Fatalf("a valid SES config: %v", err)
	}
	for _, tc := range []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"no region", map[string]string{"EMAIL_SES__REGION": ""}, []string{"EMAIL_SES__REGION"}},
		{"no topic ARN", map[string]string{"EMAIL_SES__SNS__TOPIC_ARNS": ""}, []string{"EMAIL_SES__SNS__TOPIC_ARNS"}},
		{"a topic ARN that is not an ARN", map[string]string{"EMAIL_SES__SNS__TOPIC_ARNS": "topic"}, []string{"EMAIL_SES__SNS__TOPIC_ARNS"}},
		{"endpoint with http and no allow flag", map[string]string{"EMAIL_SES__ENDPOINT": "http://localhost:4566"}, []string{"EMAIL_SES__ALLOW_INSECURE"}},
		{"message size of 30 MiB", map[string]string{"EMAIL_SES__MAX_MESSAGE_BYTES": "31457280"}, []string{"EMAIL_SES__MAX_MESSAGE_BYTES"}},
		{"message size of 3 MiB", map[string]string{"EMAIL_SES__MAX_MESSAGE_BYTES": "3145728"}, []string{"EMAIL_SES__MAX_MESSAGE_BYTES"}},
		{"timeout of 200 seconds", map[string]string{"EMAIL_SES__TIMEOUT": "200s"}, []string{"EMAIL_SES__TIMEOUT"}},
		{"lease shorter than the timeout", map[string]string{"EMAIL_WORKER__LEASE": "20s"}, []string{"EMAIL_WORKER__LEASE"}},
		{"SNS max age of 24h with a retention period of 24h", map[string]string{
			"EMAIL_SES__SNS__MAX_AGE": "24h", "EMAIL_RETENTION__PROVIDER_NOTIFICATIONS__PERIOD": "24h",
		}, []string{"EMAIL_RETENTION__PROVIDER_NOTIFICATIONS__PERIOD", "EMAIL_SES__SNS__MAX_AGE"}},
		{"retention period equal to max age plus skew plus purge interval", map[string]string{
			"EMAIL_SES__SNS__MAX_AGE": "1h", "EMAIL_RETENTION__PROVIDER_NOTIFICATIONS__PERIOD": "2h5m",
		}, []string{"EMAIL_RETENTION__PROVIDER_NOTIFICATIONS__PERIOD"}},
		{"SNS max age of 1 minute", map[string]string{"EMAIL_SES__SNS__MAX_AGE": "1m"}, []string{"EMAIL_SES__SNS__MAX_AGE"}},
		{"SNS max age of 48 hours", map[string]string{"EMAIL_SES__SNS__MAX_AGE": "48h"}, []string{"EMAIL_SES__SNS__MAX_AGE"}},
		{"11 topic ARNs", map[string]string{"EMAIL_SES__SNS__TOPIC_ARNS": strings.TrimSuffix(strings.Repeat(testTopic+",", 11), ",")}, []string{"EMAIL_SES__SNS__TOPIC_ARNS"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setSES(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			err := loadAndValidate()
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

	t.Run("a period just above max age plus skew plus purge interval", func(t *testing.T) {
		setSES(t)
		t.Setenv("EMAIL_SES__SNS__MAX_AGE", "1h")
		t.Setenv("EMAIL_RETENTION__PROVIDER_NOTIFICATIONS__PERIOD", "2h6m")
		if err := loadAndValidate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a valid pair of age and retention", func(t *testing.T) {
		setSES(t)
		t.Setenv("EMAIL_SES__SNS__MAX_AGE", "24h")
		t.Setenv("EMAIL_RETENTION__PROVIDER_NOTIFICATIONS__PERIOD", "48h")
		if err := loadAndValidate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("smtp reads no SES value", func(t *testing.T) {
		setRequired(t)
		t.Setenv("EMAIL_SES__REGION", "")
		t.Setenv("EMAIL_SES__SNS__MAX_AGE", "1m")
		if err := loadAndValidate(); err != nil {
			t.Fatalf("the SMTP provider reads a SES value: %v", err)
		}
	})

	t.Run("ses reads no SMTP value", func(t *testing.T) {
		setSES(t)
		t.Setenv("EMAIL_SMTP__TLS", "ssl3")
		t.Setenv("EMAIL_SMTP__TIMEOUT", "500s")
		if err := loadAndValidate(); err != nil {
			t.Fatalf("the SES provider reads a SMTP value: %v", err)
		}
	})
}
