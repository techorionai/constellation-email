package config_test

import (
	"net/url"
	"strings"
	"testing"
	"time"

	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	platformconfig "github.com/techorionai/constellation-platform-go/config"

	"github.com/techorionai/constellation-email/internal/config"
)

// U1 and U2: the permitted range of --timeout.
func TestCLITimeoutRange(t *testing.T) {
	for _, d := range []time.Duration{time.Second, 60 * time.Second, 10 * time.Minute} {
		if err := config.ValidateCLITimeout(d); err != nil {
			t.Errorf("%s: %v", d, err)
		}
	}
	for _, d := range []time.Duration{0, 500 * time.Millisecond, 11 * time.Minute, -time.Second} {
		if err := config.ValidateCLITimeout(d); err == nil {
			t.Errorf("%s: no error", d)
		}
	}
}

// U3: the URL function adds the limits, keeps other keys, and keeps a key that
// the URL has.
func TestU3_WithCLILimits(t *testing.T) {
	cases := []struct {
		name, in string
		timeout  time.Duration
		lock     string
		stmt     string
		other    string
	}{
		{"no query", "postgres://u:pw@h:5432/email", 3 * time.Second, "3000ms", "3000ms", ""},
		{"other keys", "postgres://u:pw@h:5432/email?sslmode=disable", 60 * time.Second, "30000ms", "30000ms", "disable"},
		{"lock present", "postgres://u:pw@h:5432/email?lock_timeout=5s&sslmode=disable", 3 * time.Second, "5s", "3000ms", "disable"},
	}
	for _, tc := range cases {
		in := clientpg.Config{URL: platformconfig.Secret(tc.in), Database: "email"}
		out, err := config.WithCLILimits(in, tc.timeout)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if in.URL.Reveal() != tc.in {
			t.Errorf("%s: the input changed", tc.name)
		}
		u, err := url.Parse(out.URL.Reveal())
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if q.Get("lock_timeout") != tc.lock || q.Get("statement_timeout") != tc.stmt || q.Get("sslmode") != tc.other {
			t.Errorf("%s: query = %v", tc.name, q)
		}
		if u.User.String() != "u:pw" || u.Host != "h:5432" || out.Database != "email" {
			t.Errorf("%s: url = %s", tc.name, u.Redacted())
		}
	}
	// The other keys keep their original text and order (R5).
	in := clientpg.Config{URL: platformconfig.Secret("postgres://u:pw@h:5432/email?sslrootcert=%2Fetc%2Fca.pem&application_name=a+b&options=-c%20x%3Dy")}
	out, err := config.WithCLILimits(in, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if want := in.URL.Reveal() + "&lock_timeout=3000ms&statement_timeout=3000ms"; out.URL.Reveal() != want {
		t.Errorf("url = %s, want %s", out.URL.Reveal(), want)
	}
	_, err = config.WithCLILimits(clientpg.Config{URL: "postgres://u:secretpw@h:bad port/x"}, time.Second)
	if err == nil || strings.Contains(err.Error(), "secretpw") {
		t.Fatalf("error = %v", err)
	}
}
