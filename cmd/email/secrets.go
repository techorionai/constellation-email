package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/techorionai/constellation-platform-go/secrets"

	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/services"
)

const usageText = "usage: email secrets put [--timeout <duration>] <name> (the value is on the standard input) | email secrets delete [--timeout <duration>] <name>\n--timeout is from 1s to 10m. The default is 60s."

// runSecrets runs the subcommands "secrets put" and "secrets delete". The value
// of a secret comes from the standard input, so it is not in the shell history
// and not in the list of processes. The output never has the value.
func runSecrets(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "put" && args[0] != "delete") {
		_, _ = fmt.Fprintln(stderr, usageText)
		return 2
	}
	action := args[0]
	fs := flag.NewFlagSet("secrets "+action, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	timeout := timeoutFlag(fs)
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 1 || !checkTimeout(*timeout) {
		_, _ = fmt.Fprintln(stderr, usageText)
		return 2
	}
	name := fs.Arg(0)
	cfg, err := config.LoadSecretsCLI()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "config error: %v\n", err)
		return 1
	}
	cfg.Database, err = config.WithCLILimits(cfg.Database, *timeout)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "config error: %v\n", err)
		return 1
	}
	steps := &services.Steps{}
	err = runCLI(*timeout, steps, func(ctx context.Context) error {
		if action == "put" {
			// The read is in the work function, so the time limit and the
			// signals also apply to a standard input that blocks.
			value, err := io.ReadAll(io.LimitReader(stdin, secrets.MaxValueSize+2))
			if err != nil {
				return fmt.Errorf("read the value: %w", err)
			}
			// A shell adds a newline at the end of an echoed value. It is no
			// part of the secret.
			value = bytes.TrimSuffix(bytes.TrimSuffix(value, []byte("\n")), []byte("\r"))
			return services.PutSecret(ctx, cfg, name, value)
		}
		return services.DeleteSecret(ctx, cfg, name)
	})
	if err != nil {
		if text, ok := cliFailure("secrets "+action, err, *timeout, steps); ok {
			_, _ = fmt.Fprintln(stderr, text)
			return 1
		}
		_, _ = fmt.Fprintf(stderr, "secrets %s failed: %s\n", action, secretError(err))
		return 1
	}
	if action == "put" {
		_, _ = fmt.Fprintln(stdout, "stored")
	} else {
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
