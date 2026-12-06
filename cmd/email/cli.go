package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/services"
)

// cliGrace is the time that a subcommand gives its work to return after the
// context ends. After it, the process exits and the work stops with it.
const cliGrace = 2 * time.Second

// timeoutFlag adds the --timeout flag to fs. The value is checked with
// checkTimeout after the parse.
func timeoutFlag(fs *flag.FlagSet) *time.Duration {
	d := new(time.Duration)
	fs.DurationVar(d, "timeout", config.CLITimeoutDefault, "total time limit of the command, from 1s to 10m")
	return d
}

// checkTimeout reports whether d is in the permitted range.
func checkTimeout(d time.Duration) bool {
	return config.ValidateCLITimeout(d) == nil
}

// runCLI runs work with the time limit and the signal handling of the operator
// subcommands. The first SIGINT or SIGTERM cancels the context. A second signal
// uses the default behavior and ends the process.
func runCLI(timeout time.Duration, steps *services.Steps, work func(ctx context.Context) error) error {
	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-sigCtx.Done()
		stop()
	}()
	return runLimited(sigCtx, timeout, cliGrace, steps, work)
}

// runLimited runs work in a goroutine with a total time limit. When the context
// ends, it waits at most grace for work to return. A step that ignores the
// context cannot keep the caller alive.
func runLimited(parent context.Context, timeout, grace time.Duration, steps *services.Steps, work func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- work(services.ContextWithSteps(ctx, steps)) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return ctx.Err()
	}
}

// cliFailure gives the text of an error that all operator subcommands report
// in the same way: a time limit, an interrupt, and a migration set that is not
// current. The second value is false for another error.
func cliFailure(sub string, err error, timeout time.Duration, steps *services.Steps) (string, bool) {
	var pending *services.MigrationPendingError
	var dirty *services.MigrationDirtyError
	switch {
	case errors.As(err, &pending):
		return fmt.Sprintf("%s: %s", sub, pending), true
	case errors.As(err, &dirty):
		return fmt.Sprintf("%s: %s", sub, dirty), true
	case errors.Is(err, context.DeadlineExceeded) || (hasPgCode(err, "55P03", "57014") && !errors.Is(err, context.Canceled)):
		return fmt.Sprintf("%s: time limit %s passed while %s. Another session can hold a lock. See docs/operations.md.", sub, timeout, steps.Current()), true
	case errors.Is(err, context.Canceled):
		return fmt.Sprintf("%s: stopped by a signal while %s.", sub, steps.Current()), true
	}
	return "", false
}

// hasPgCode reports whether err has a PostgreSQL error with one of the codes.
func hasPgCode(err error, codes ...string) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	for _, c := range codes {
		if pgErr.Code == c {
			return true
		}
	}
	return false
}
