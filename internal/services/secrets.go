package services

import (
	"context"
	"errors"
	"fmt"

	"github.com/techorionai/constellation-platform-go/audit"
	auditpg "github.com/techorionai/constellation-platform-go/audit/postgres"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	"github.com/techorionai/constellation-platform-go/secrets"
	secretspg "github.com/techorionai/constellation-platform-go/secrets/postgres"
	"github.com/techorionai/constellation-platform-go/transaction"
	txpg "github.com/techorionai/constellation-platform-go/transaction/postgres"

	"github.com/techorionai/constellation-email/internal/config"
)

// Actions of the audit entries of the secrets subcommands.
const (
	ActionSecretPut    = "email:secret:put"
	ActionSecretDelete = "email:secret:delete"
	targetSecret       = "secret"
	// operatorActor is the actor of the audit entries of the subcommands. The
	// subcommands have no principal.
	operatorActor = "operator"
)

// ErrSecretNotFound means that the secret to delete does not exist.
var ErrSecretNotFound = errors.New("the secret does not exist")

// secretsCommand runs fn with the secrets service and the audit writer in one
// transaction. The command runs no migration. It stops if a set is not current.
// The relay of a running service moves the audit entry to the audit
// stream.
func secretsCommand(ctx context.Context, cfg config.SecretsCLI, action, name string, fn func(ctx context.Context, svc *secrets.Service) error) error {
	ring, err := secrets.NewKeyRing(cfg.Secrets)
	if err != nil {
		return fmt.Errorf("secrets: %w", err)
	}
	setStep(ctx, "connect")
	db, err := clientpg.New(ctx, cfg.Database)
	if err != nil {
		return fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	defer db.Close()
	if err := CheckMigrations(ctx, db); err != nil {
		return err
	}
	setStep(ctx, "command")
	writer, err := audit.New(auditpg.NewInserter(), audit.Config{App: appName, ClientID: operatorActor})
	if err != nil {
		return fmt.Errorf("make the audit writer: %w", err)
	}
	svc := secrets.NewService(ring, secretspg.NewRepository(db.Pool))
	return txpg.NewTransactor(db.Pool).WithinTx(ctx, func(ctx context.Context) error {
		if err := fn(ctx, svc); err != nil {
			return err
		}
		return writer.Write(ctx, audit.Entry{
			Action: action, Result: audit.Success, Target: &audit.Target{Type: targetSecret, ID: name},
			Summary: "Secret changed by an operator", Details: map[string]any{"secretName": name, "origin": "cli"},
		})
	}, transaction.Name("secrets_command"))
}

// PutSecret stores a secret value and writes the audit entry. The entry has the
// name and no value.
func PutSecret(ctx context.Context, cfg config.SecretsCLI, name string, value []byte) error {
	return secretsCommand(ctx, cfg, ActionSecretPut, name, func(ctx context.Context, svc *secrets.Service) error {
		return svc.Put(ctx, name, value)
	})
}

// DeleteSecret removes a secret and writes the audit entry. It returns
// ErrSecretNotFound if the secret does not exist.
func DeleteSecret(ctx context.Context, cfg config.SecretsCLI, name string) error {
	err := secretsCommand(ctx, cfg, ActionSecretDelete, name, func(ctx context.Context, svc *secrets.Service) error {
		return svc.Delete(ctx, name)
	})
	if errors.Is(err, secrets.ErrNotFound) {
		return ErrSecretNotFound
	}
	return err
}
