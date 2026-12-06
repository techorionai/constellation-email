package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/techorionai/constellation-email/internal/services"
)

// timeoutArgs are the calls of the subcommands with a --timeout value.
func timeoutArgs(value string) map[string][]string {
	return map[string][]string{
		"sender-rules create": {"sender-rules", "create", "--timeout", value, "--app", "x", "--kind", "domain", "--value", "example.com"},
		"secrets put":         {"secrets", "put", "--timeout", value, "name"},
		"secrets delete":      {"secrets", "delete", "--timeout", value, "name"},
	}
}

// U1: a value in the range passes the usage check. The call then stops at the
// config check, because the test has no database in the environment.
func TestU1_TimeoutAccepted(t *testing.T) {
	t.Setenv("EMAIL_DATABASE__URL", "")
	for _, v := range []string{"1s", "60s", "10m"} {
		for name, args := range timeoutArgs(v) {
			var stdout, stderr bytes.Buffer
			if got := run(args, &stdout, &stderr); got != 1 || !strings.Contains(stderr.String(), "config error") {
				t.Errorf("%s %s: exit code = %d, stderr = %q", name, v, got, stderr.String())
			}
		}
	}
}

// U2 and U6: a value out of the range gives the usage text and exit code 2.
func TestU2_U6_TimeoutRejected(t *testing.T) {
	for _, v := range []string{"0", "500ms", "11m", "abc"} {
		for name, args := range timeoutArgs(v) {
			var stdout, stderr bytes.Buffer
			if got := run(args, &stdout, &stderr); got != 2 {
				t.Errorf("%s %s: exit code = %d, want 2", name, v, got)
			}
			if !strings.Contains(stderr.String(), "--timeout <duration>") {
				t.Errorf("%s %s: stderr = %q", name, v, stderr.String())
			}
		}
	}
	for _, usage := range []string{senderRulesUsage, usageText} {
		if strings.Count(usage, "--timeout <duration>") < 1 {
			t.Errorf("usage has no --timeout: %q", usage)
		}
	}
}

// U4: a time limit error gives the same text with the step, for each of the 3
// errors.
func TestU4_TimeLimitText(t *testing.T) {
	errs := map[string]error{
		"deadline": fmt.Errorf("connect: %w", context.DeadlineExceeded),
		"55P03":    fmt.Errorf("x: %w", &pgconn.PgError{Code: "55P03"}),
		"57014":    fmt.Errorf("x: %w", &pgconn.PgError{Code: "57014"}),
	}
	for _, step := range []string{"connect", "migration check: schema_migrations", "command"} {
		steps := &services.Steps{}
		steps.Set(step)
		want := "sender-rules create: time limit 3s passed while " + step + ". Another session can hold a lock. See docs/operations.md."
		for name, err := range errs {
			got, ok := cliFailure("sender-rules create", err, 3*time.Second, steps)
			if !ok || got != want {
				t.Errorf("%s, %s: got %q, %v", name, step, got, ok)
			}
		}
	}
	got, ok := cliFailure("secrets put", context.Canceled, time.Second, &services.Steps{})
	if !ok || !strings.Contains(got, "stopped by a signal while start") {
		t.Errorf("canceled: %q, %v", got, ok)
	}
}

// U5: the migration errors have their text. Other errors are not handled here.
func TestU5_MigrationAndOtherErrors(t *testing.T) {
	steps := &services.Steps{}
	got, ok := cliFailure("sender-rules list", fmt.Errorf("w: %w", &services.MigrationPendingError{Set: "s1"}), time.Second, steps)
	if !ok || got != "sender-rules list: migration set s1 is not current. Start the email service first, then run the command again." {
		t.Errorf("pending: %q", got)
	}
	got, ok = cliFailure("secrets put", &services.MigrationDirtyError{Set: "s2", Version: 4}, time.Second, steps)
	if !ok || got != "secrets put: migration set s2 has a dirty version 4. See docs/operations.md." {
		t.Errorf("dirty: %q", got)
	}
	if _, ok := cliFailure("x", errors.New("boom"), time.Second, steps); ok {
		t.Error("a plain error is handled")
	}
}

// U8: a work function that ignores the context cannot keep the runner alive.
func TestU8_RunnerBound(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	start := time.Now()
	err := runLimited(context.Background(), time.Second, cliGrace, &services.Steps{}, func(context.Context) error {
		<-block
		return nil
	})
	if elapsed := time.Since(start); elapsed > 4*time.Second || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("elapsed = %s, error = %v", elapsed, err)
	}
}
