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

// U15 and U16: the S3 settings of SES receiving. Each error names the variable. A
// start with no bucket has no stored form. The SMTP provider reads no
// EMAIL_SES__INBOUND__ value.
func TestU16_SESInboundConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"S3 timeout of 1 s", map[string]string{"EMAIL_SES__INBOUND__S3_BUCKET": "bkt", "EMAIL_SES__INBOUND__S3_TIMEOUT": "1s"}, "EMAIL_SES__INBOUND__S3_TIMEOUT"},
		{"S3 timeout of 300 s with a process timeout of 5 min", map[string]string{
			"EMAIL_SES__INBOUND__S3_BUCKET": "bkt", "EMAIL_SES__INBOUND__S3_TIMEOUT": "300s", "EMAIL_INBOUND__PROCESS_TIMEOUT": "5m",
		}, "EMAIL_SES__INBOUND__S3_TIMEOUT"},
		// R3: the check of the timeout runs also with no bucket (decision D15).
		{"S3 timeout of 300 s with no bucket", map[string]string{
			"EMAIL_SES__INBOUND__S3_TIMEOUT": "300s", "EMAIL_INBOUND__PROCESS_TIMEOUT": "5m",
		}, "EMAIL_SES__INBOUND__S3_TIMEOUT"},
		// R13: each error names the real variable.
		{"S3 endpoint with http and no allow flag", map[string]string{
			"EMAIL_SES__INBOUND__S3_BUCKET": "bkt", "EMAIL_SES__INBOUND__S3_ENDPOINT": "http://localhost:4566",
		}, "EMAIL_SES__ALLOW_INSECURE"},
		{"S3 endpoint that is not a URL", map[string]string{
			"EMAIL_SES__INBOUND__S3_BUCKET": "bkt", "EMAIL_SES__INBOUND__S3_ENDPOINT": "localhost",
		}, "EMAIL_SES__INBOUND__S3_ENDPOINT"},
		{"no S3 region", map[string]string{"EMAIL_SES__INBOUND__S3_BUCKET": "bkt", "EMAIL_SES__REGION": ""}, "EMAIL_SES__INBOUND__S3_REGION"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setSES(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			err := loadAndValidate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want the variable %s", err, tc.want)
			}
		})
	}
	t.Run("ses with inbound on and no bucket", func(t *testing.T) {
		setSES(t)
		t.Setenv("EMAIL_INBOUND__ENABLED", "true")
		t.Setenv("EMAIL_DATABASE__MAX_CONNS", "20")
		if err := loadAndValidate(); err != nil {
			t.Fatalf("a start with no bucket must be valid: %v", err)
		}
	})
	// R10: the SES endpoint is not an S3 endpoint. A bad SES endpoint names its own
	// variable. A good S3 endpoint with an https SES endpoint is valid.
	t.Run("S3 endpoint is own setting", func(t *testing.T) {
		setSES(t)
		t.Setenv("EMAIL_SES__INBOUND__S3_BUCKET", "bkt")
		t.Setenv("EMAIL_SES__ALLOW_INSECURE", "true")
		t.Setenv("EMAIL_SES__ENDPOINT", "https://email.us-east-1.amazonaws.com")
		t.Setenv("EMAIL_SES__INBOUND__S3_ENDPOINT", "http://localhost:4566")
		if err := loadAndValidate(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("ses with a bucket", func(t *testing.T) {
		setSES(t)
		t.Setenv("EMAIL_INBOUND__ENABLED", "true")
		t.Setenv("EMAIL_DATABASE__MAX_CONNS", "20")
		t.Setenv("EMAIL_SES__INBOUND__S3_BUCKET", "bkt")
		if err := loadAndValidate(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("smtp reads no S3 value", func(t *testing.T) {
		setRequired(t)
		t.Setenv("EMAIL_SES__INBOUND__S3_BUCKET", "bkt")
		t.Setenv("EMAIL_SES__INBOUND__S3_TIMEOUT", "1s")
		t.Setenv("EMAIL_SES__REGION", "")
		if err := loadAndValidate(); err != nil {
			t.Fatalf("the SMTP start must not read EMAIL_SES__ values: %v", err)
		}
	})
}
