package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// U6: the healthcheck command exits 0 for a ready server, and 1 for a server
// that is not ready and for no server.
func TestU6_Healthcheck(t *testing.T) {
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer ready.Close()
	notReady := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer notReady.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	goneURL := gone.URL
	gone.Close()

	for name, tc := range map[string]struct {
		url  string
		want int
	}{"ready": {ready.URL, 0}, "not ready": {notReady.URL, 1}, "no server": {goneURL, 1}} {
		var stdout, stderr bytes.Buffer
		if got := healthcheck(context.Background(), tc.url, &stdout, &stderr); got != tc.want {
			t.Fatalf("%s: exit code = %d, want %d", name, got, tc.want)
		}
	}
}

func TestUnknownCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if got := run([]string{"nope"}, &stdout, &stderr); got != 2 {
		t.Fatalf("exit code = %d, want 2", got)
	}
}

func TestHealthcheckAddress(t *testing.T) {
	t.Setenv("EMAIL_ADMIN__ADDR", "no-port")
	var stdout, stderr bytes.Buffer
	if got := runHealthcheck(&stdout, &stderr); got != 1 {
		t.Fatalf("exit code = %d, want 1", got)
	}
}

// The secrets subcommands need a subcommand and a name. A wrong call gives the
// usage text and exit code 2, and it does not read the standard input.
func TestSecretsUsage(t *testing.T) {
	for _, args := range [][]string{{"secrets"}, {"secrets", "put"}, {"secrets", "list", "x"}, {"secrets", "put", "a", "b"}, {"secrets", "delete"}} {
		var stdout, stderr bytes.Buffer
		if got := run(args, &stdout, &stderr); got != 2 {
			t.Fatalf("%v: exit code = %d, want 2", args, got)
		}
		if !strings.Contains(stderr.String(), "usage: email secrets put <name>") {
			t.Fatalf("%v: stderr = %q", args, stderr.String())
		}
	}
}

// With no master key in the environment, the subcommand fails with a config
// error and no value in the output.
func TestSecretsNeedConfig(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if got := runSecrets([]string{"put", "smtp/password"}, strings.NewReader("top-secret-value\n"), &stdout, &stderr); got != 1 {
		t.Fatalf("exit code = %d, want 1", got)
	}
	if strings.Contains(stdout.String()+stderr.String(), "top-secret-value") || !strings.Contains(stderr.String(), "config error") {
		t.Fatalf("output = %q %q", stdout.String(), stderr.String())
	}
}

// U1, U2, and U3: a wrong call of sender-rules gives the usage text and exit
// code 2. No config is loaded.
func TestSenderRulesUsage(t *testing.T) {
	for _, args := range [][]string{
		{"sender-rules"},
		{"sender-rules", "nope"},
		{"sender-rules", "create", "--kind", "address", "--value", "a@b.c"},
		{"sender-rules", "create", "--app", "x", "--value", "a@b.c"},
		{"sender-rules", "create", "--app", "x", "--kind", "address"},
		{"sender-rules", "create", "--app", "x", "--kind", "address", "--value", "a@b.c", "--extra", "1"},
		{"sender-rules", "list", "--bad"},
		{"sender-rules", "delete"},
		{"sender-rules", "delete", "--id", "not-a-uuid"},
	} {
		var stdout, stderr bytes.Buffer
		if got := run(args, &stdout, &stderr); got != 2 {
			t.Fatalf("%v: exit code = %d, want 2", args, got)
		}
		if !strings.Contains(stderr.String(), "usage:") {
			t.Fatalf("%v: stderr = %q", args, stderr.String())
		}
	}
}
