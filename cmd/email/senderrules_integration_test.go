//go:build integration

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-email/resources/test/testserver"
)

// env is the shared containers of the package.
var env *testserver.Env

func TestMain(m *testing.M) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	e, err := testserver.NewEnv(ctx)
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "the test environment does not start: %v\n", err)
		os.Exit(1)
	}
	env = e
	code := m.Run()
	env.Close()
	os.Exit(code)
}

// runRules runs the sender-rules subcommand and gives the exit code and the output.
func runRules(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := runSenderRules(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// TestRunSenderRules covers the output and the exit code of each subcommand
// (R1, R2, R3): create, exists, list, delete, not found, and validation error.
func TestRunSenderRules(t *testing.T) {
	db := env.NewDB(t)
	t.Setenv("EMAIL_DATABASE__URL", string(db.URL))
	t.Setenv("EMAIL_DATABASE__NAME", db.Name)

	code, out, errOut := runRules("create", "--app", "helpdesk", "--kind", "address", "--value", "Support@Example.com")
	if code != 0 || !strings.HasPrefix(out, "created ") || errOut != "" {
		t.Fatalf("create: code = %d, stdout = %q, stderr = %q", code, out, errOut)
	}
	id := strings.TrimSpace(strings.TrimPrefix(out, "created "))

	code, out, _ = runRules("create", "--app", "helpdesk", "--kind", "address", "--value", "support@example.com")
	if code != 0 || out != "exists "+id+"\n" {
		t.Fatalf("create again: code = %d, stdout = %q", code, out)
	}

	code, out, _ = runRules("list", "--app", "helpdesk")
	if want := id + " helpdesk address support@example.com\n"; code != 0 || out != want {
		t.Fatalf("list: code = %d, stdout = %q, want %q", code, out, want)
	}

	code, out, errOut = runRules("create", "--app", "helpdesk", "--kind", "address", "--value", "example.com")
	if code != 1 || out != "" || !strings.HasPrefix(errOut, "sender-rules create failed: ") || !strings.Contains(errOut, "value") {
		t.Fatalf("invalid create: code = %d, stdout = %q, stderr = %q", code, out, errOut)
	}

	code, out, errOut = runRules("delete", "--id", id)
	if code != 0 || out != "deleted\n" || errOut != "" {
		t.Fatalf("delete: code = %d, stdout = %q, stderr = %q", code, out, errOut)
	}

	code, out, errOut = runRules("delete", "--id", id)
	if code != 1 || out != "" || errOut != "sender-rules delete failed: the rule is not found\n" {
		t.Fatalf("delete again: code = %d, stdout = %q, stderr = %q", code, out, errOut)
	}

	code, out, _ = runRules("list", "--app", "helpdesk")
	if code != 0 || out != "" {
		t.Fatalf("list after delete: code = %d, stdout = %q", code, out)
	}
}
