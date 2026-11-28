package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/signal"
	"syscall"

	"github.com/techorionai/constellation-platform-go/secrets"

	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/services"
)

const usageText = "usage: email secrets put <name> (the value is on the standard input) | email secrets delete <name>"

// runSecrets runs the subcommands "secrets put" and "secrets delete". The value
// of a secret comes from the standard input, so it is not in the shell history
// and not in the list of processes. The output never has the value.
func runSecrets(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 2 || (args[0] != "put" && args[0] != "delete") {
		_, _ = fmt.Fprintln(stderr, usageText)
		return 2
	}
	action, name := args[0], args[1]
	cfg, err := config.LoadSecretsCLI()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "config error: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	switch action {
	case "put":
		value, err := io.ReadAll(io.LimitReader(stdin, secrets.MaxValueSize+2))
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "read the value: %v\n", err)
			return 1
		}
		// A shell adds a newline at the end of an echoed value. It is no part of
		// the secret.
		value = bytes.TrimSuffix(bytes.TrimSuffix(value, []byte("\n")), []byte("\r"))
		if err := services.PutSecret(ctx, cfg, name, value); err != nil {
			_, _ = fmt.Fprintf(stderr, "secrets put failed: %s\n", secretError(err))
			return 1
		}
		_, _ = fmt.Fprintln(stdout, "stored")
	case "delete":
		if err := services.DeleteSecret(ctx, cfg, name); err != nil {
			_, _ = fmt.Fprintf(stderr, "secrets delete failed: %s\n", secretError(err))
			return 1
		}
		_, _ = fmt.Fprintln(stdout, "deleted")
	}
	return 0
}

// secretError gives the text of an error of a subcommand. The text of the secrets
// package has no value and no key.
func secretError(err error) string {
	switch {
	case errors.Is(err, secrets.ErrInvalidName):
		return "the name must match ^[a-z0-9][a-z0-9._:/-]{0,199}$"
	case errors.Is(err, secrets.ErrEmptyValue):
		return "the value is empty"
	case errors.Is(err, secrets.ErrTooLarge):
		return "the value is larger than 64 KiB"
	}
	return err.Error()
}
