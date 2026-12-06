//go:build integration

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"

	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/services"
	"github.com/techorionai/constellation-email/resources/test/testserver"
)

// env is the shared containers of the package.
var env *testserver.Env

func TestMain(m *testing.M) {
	// I8 starts the test binary as the CLI. The helper mode skips the containers.
	if args := os.Getenv("EMAIL_CLI_HELPER_ARGS"); args != "" {
		os.Exit(runSenderRules(strings.Split(args, " "), os.Stdout, os.Stderr))
	}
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
	migrateDB(t, db)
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

// migrateDB runs the migrations of the service. The subcommands do not run them.
func migrateDB(t *testing.T, db testserver.DB) {
	t.Helper()
	var cfg config.SenderRulesCLI
	cfg.Database.URL, cfg.Database.Database, cfg.Database.MaxConns, cfg.Database.ConnectTimeout = db.URL, db.Name, 4, 5*time.Second
	client, err := clientpg.New(context.Background(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := services.RunMigrations(context.Background(), client); err != nil {
		t.Fatal(err)
	}
}

// lockRules locks the table of the rules in another session until the end of the test.
func lockRules(t *testing.T, db testserver.DB) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Pool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	if _, err := tx.Exec(ctx, `LOCK TABLE sender_rules IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
}

// I7: with a lock on the table of the rules, the command ends with exit code 1
// and the time limit text. With no lock, the same command completes.
func TestIssue16_I7_TimeLimit(t *testing.T) {
	db := env.NewDB(t)
	migrateDB(t, db)
	t.Setenv("EMAIL_DATABASE__URL", string(db.URL))
	t.Setenv("EMAIL_DATABASE__NAME", db.Name)
	code, out, errOut := runRules("create", "--timeout", "3s", "--app", "pager", "--kind", "domain", "--value", "example.com")
	if code != 0 || !strings.HasPrefix(out, "created ") || errOut != "" {
		t.Fatalf("no lock: code = %d, stdout = %q, stderr = %q", code, out, errOut)
	}
	lockRules(t, db)
	start := time.Now()
	code, out, errOut = runRules("create", "--timeout", "3s", "--app", "pager", "--kind", "domain", "--value", "example.org")
	if code != 1 || out != "" || !strings.Contains(errOut, "sender-rules create: time limit 3s passed while command.") {
		t.Fatalf("lock: code = %d, stdout = %q, stderr = %q", code, out, errOut)
	}
	if elapsed := time.Since(start); elapsed >= 6*time.Second {
		t.Fatalf("elapsed = %s", elapsed)
	}
}

// I8: two SIGINT end the process, also with a long time limit.
func TestIssue16_I8_SecondSignal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the signals need a POSIX system")
	}
	db := env.NewDB(t)
	migrateDB(t, db)
	lockRules(t, db)
	cmd := exec.CommandContext(context.Background(), os.Args[0]) //nolint:gosec // the test starts its own binary
	cmd.Env = append(os.Environ(),
		"EMAIL_CLI_HELPER_ARGS=create --timeout 10m --app pager --kind domain --value example.com",
		"EMAIL_DATABASE__URL="+string(db.URL), "EMAIL_DATABASE__NAME="+db.Name)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second) // the command reaches the locked table
	start := time.Now()
	_ = cmd.Process.Signal(syscall.SIGINT)
	time.Sleep(100 * time.Millisecond)
	_ = cmd.Process.Signal(syscall.SIGINT)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the process ended with exit code 0")
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the process did not end in 5 seconds")
	}
	if elapsed := time.Since(start); elapsed >= 5*time.Second {
		t.Fatalf("elapsed = %s", elapsed)
	}
}
