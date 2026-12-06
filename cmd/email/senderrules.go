package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/google/uuid"

	"github.com/techorionai/constellation-email/internal/app/commands"
	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/services"
)

const senderRulesUsage = `usage:
  email sender-rules create [--timeout <duration>] --app <app> --kind <domain|address> --value <value>
  email sender-rules list [--timeout <duration>] [--app <app>]
  email sender-rules delete [--timeout <duration>] --id <uuid>
--timeout is from 1s to 10m. The default is 60s.`

// runSenderRules runs the subcommands "sender-rules create", "sender-rules list",
// and "sender-rules delete". They use the same application commands as the API.
// Exit codes: 0 success, 1 error, 2 usage error.
func runSenderRules(args []string, stdout, stderr io.Writer) int {
	usage := func() int {
		_, _ = fmt.Fprintln(stderr, senderRulesUsage)
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	action, rest := args[0], args[1:]
	fs := flag.NewFlagSet("sender-rules "+action, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var app, kind, value, id string
	timeout := timeoutFlag(fs)
	switch action {
	case "create":
		fs.StringVar(&app, "app", "", "")
		fs.StringVar(&kind, "kind", "", "")
		fs.StringVar(&value, "value", "", "")
	case "list":
		fs.StringVar(&app, "app", "", "")
	case "delete":
		fs.StringVar(&id, "id", "", "")
	default:
		return usage()
	}
	if err := fs.Parse(rest); err != nil || fs.NArg() != 0 {
		return usage()
	}
	if !checkTimeout(*timeout) {
		return usage()
	}
	switch action {
	case "create":
		if app == "" || kind == "" || value == "" {
			return usage()
		}
	case "delete":
		parsed, err := uuid.Parse(id)
		if err != nil {
			return usage()
		}
		id = strings.ToLower(parsed.String())
	}
	cfg, err := config.LoadSenderRulesCLI()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "config error: %v\n", err)
		return 1
	}
	cfg.Database, err = config.WithCLILimits(cfg.Database, *timeout)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "config error: %v\n", err)
		return 1
	}
	sub := "sender-rules " + action
	steps := &services.Steps{}
	var output string
	err = runCLI(*timeout, steps, func(ctx context.Context) error {
		switch action {
		case "create":
			rule, existed, err := services.CreateSenderRule(ctx, cfg, domain.NewSenderRuleInput{App: app, Kind: kind, Value: value})
			if err != nil {
				return err
			}
			word := "created"
			if existed {
				word = "exists"
			}
			output = fmt.Sprintf("%s %s\n", word, rule.ID)
		case "list":
			rules, err := services.ListSenderRules(ctx, cfg, app)
			if err != nil {
				return err
			}
			var b strings.Builder
			for _, r := range rules {
				_, _ = fmt.Fprintf(&b, "%s %s %s %s\n", r.ID, r.App, r.Kind, r.Value)
			}
			output = b.String()
		case "delete":
			if err := services.DeleteSenderRule(ctx, cfg, id); err != nil {
				return err
			}
			output = "deleted\n"
		}
		return nil
	})
	if err != nil {
		if text, ok := cliFailure(sub, err, *timeout, steps); ok {
			_, _ = fmt.Fprintln(stderr, text)
			return 1
		}
		return failSenderRules(stderr, action, err)
	}
	_, _ = fmt.Fprint(stdout, output)
	return 0
}

// failSenderRules writes the error text and gives the exit code 1.
func failSenderRules(stderr io.Writer, action string, err error) int {
	_, _ = fmt.Fprintf(stderr, "sender-rules %s failed: %s\n", action, senderRuleError(err))
	return 1
}

// senderRuleError gives the text of an error. The text of a validation error has
// the fields and no value of the request.
func senderRuleError(err error) string {
	if ve, ok := apperrors.AsValidationError(err); ok {
		parts := make([]string, 0, len(ve.Fields))
		for _, f := range ve.Fields {
			parts = append(parts, f.Field+": "+f.Message)
		}
		if len(parts) == 0 {
			return ve.Code
		}
		return ve.Code + " (" + strings.Join(parts, ", ") + ")"
	}
	if p, ok := apperrors.AsProblem(err); ok {
		if p.Code == commands.CodeSenderRuleNotFound {
			return "the rule is not found"
		}
		return p.Detail
	}
	return err.Error()
}
