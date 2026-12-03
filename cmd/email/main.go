// Command email runs the email service.
//
// Usage:
//
//	email               Start the server.
//	email healthcheck   Exit 0 if /readyz of the admin port is 200.
//	email secrets put <name>      Store a secret. The value is on the standard input.
//	email secrets delete <name>   Delete a secret.
//	email sender-rules create --app <app> --kind <domain|address> --value <value>
//	email sender-rules list [--app <app>]
//	email sender-rules delete --id <uuid>
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/techorionai/constellation-platform-go/telemetry"

	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/services"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const shutdownTimeout = 30 * time.Second

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return serve(stderr)
	}
	switch args[0] {
	case "healthcheck":
		return runHealthcheck(stdout, stderr)
	case "sender-rules":
		return runSenderRules(args[1:], stdout, stderr)
	case "secrets":
		return runSecrets(args[1:], os.Stdin, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		return 2
	}
}

func serve(stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "config error: %v\n", err)
		return 1
	}
	if err := services.ValidateConfig(cfg); err != nil {
		_, _ = fmt.Fprintf(stderr, "config error: %v\n", err)
		return 1
	}
	tel, err := telemetry.Setup(ctx, telemetry.Options{ServiceName: "email", ServiceVersion: version, LogLevel: cfg.LogLevel})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "telemetry error: %v\n", err)
		return 1
	}
	defer func() { _ = tel.Shutdown(context.WithoutCancel(ctx)) }()

	app, err := services.Start(ctx, cfg)
	if err != nil {
		slog.ErrorContext(ctx, "the service cannot start", "error", err)
		return 1
	}
	slog.InfoContext(ctx, "the service is running", "public_addr", app.PublicAddr(), "admin_addr", app.AdminAddr())

	<-ctx.Done()
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := app.Shutdown(sctx); err != nil {
		slog.ErrorContext(ctx, "the service did not stop cleanly", "error", err)
		return 1
	}
	return 0
}
