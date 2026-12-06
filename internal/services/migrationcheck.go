package services

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	auditpg "github.com/techorionai/constellation-platform-go/audit/postgres"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	"github.com/techorionai/constellation-platform-go/migrate"
	outboxpg "github.com/techorionai/constellation-platform-go/outbox/postgres"
	secretspg "github.com/techorionai/constellation-platform-go/secrets/postgres"

	"github.com/techorionai/constellation-email/migrations"
)

// MigrationPendingError means that a migration set is not at the newest
// version. The operator subcommands do not run migrations. The service does.
type MigrationPendingError struct {
	// Set is the name of the version table of the set.
	Set string
}

func (e *MigrationPendingError) Error() string {
	return fmt.Sprintf("migration set %s is not current. Start the email service first, then run the command again.", e.Set)
}

// MigrationDirtyError means that a migration set has a dirty version.
type MigrationDirtyError struct {
	Set     string
	Version int64
}

func (e *MigrationDirtyError) Error() string {
	return fmt.Sprintf("migration set %s has a dirty version %d. See docs/operations.md.", e.Set, e.Version)
}

// Steps records the step that a subcommand is in. A time limit error uses it to
// name the step that did not end. It is safe for concurrent use.
type Steps struct {
	mu   sync.Mutex
	name string
}

// Set records the current step.
func (s *Steps) Set(name string) {
	s.mu.Lock()
	s.name = name
	s.mu.Unlock()
}

// Current returns the current step, or "start" if no step is set.
func (s *Steps) Current() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.name == "" {
		return "start"
	}
	return s.name
}

type stepsKey struct{}

// ContextWithSteps returns a context that carries s.
func ContextWithSteps(ctx context.Context, s *Steps) context.Context {
	return context.WithValue(ctx, stepsKey{}, s)
}

// setStep records the step in the tracker of ctx. It does nothing if ctx has none.
func setStep(ctx context.Context, name string) {
	if s, ok := ctx.Value(stepsKey{}).(*Steps); ok {
		s.Set(name)
	}
}

// migrationSet is a migration set that RunMigrations runs.
type migrationSet struct {
	table string
	files fs.FS
}

// migrationSets lists the sets in the order of RunMigrations.
func migrationSets() []migrationSet {
	return []migrationSet{
		{outboxpg.MigrationsTable, outboxpg.Migrations()},
		{auditpg.MigrationsTable, auditpg.Migrations()},
		{secretspg.MigrationsTable, secretspg.Migrations()},
		{migrate.DefaultName, migrations.Files},
	}
}

var upFilePattern = regexp.MustCompile(`^(\d+)_.*\.up\.sql$`)

// newestVersion returns the highest version of the up files at the root of files.
func newestVersion(files fs.FS) (uint64, error) {
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return 0, err
	}
	var newest uint64
	for _, e := range entries {
		m := upFilePattern.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		v, err := strconv.ParseUint(m[1], 10, 64)
		if err != nil {
			return 0, err
		}
		newest = max(newest, v)
	}
	return newest, nil
}

// judgeVersion compares the stored version of a set with the newest file. found
// is false if the version table has no row. A version that is higher than the
// newest file is current, as in the migrator.
func judgeVersion(set string, found bool, version int64, dirty bool, newest uint64) error {
	if found && dirty {
		return &MigrationDirtyError{Set: set, Version: version}
	}
	if !found || version < 0 || uint64(version) < newest {
		return &MigrationPendingError{Set: set}
	}
	return nil
}

// CheckMigrations reads the version of each migration set. It runs no
// migration and takes no advisory lock. It returns a *MigrationPendingError or
// a *MigrationDirtyError for the first set that is not current.
func CheckMigrations(ctx context.Context, db *clientpg.Client) error {
	for _, set := range migrationSets() {
		setStep(ctx, "migration check: "+set.table)
		newest, err := newestVersion(set.files)
		if err != nil {
			return fmt.Errorf("read the migration files of %s: %w", set.table, err)
		}
		var (
			version int64
			dirty   bool
		)
		err = db.Pool.QueryRow(ctx, `SELECT version, dirty FROM `+pgx.Identifier{set.table}.Sanitize()+` LIMIT 1`).Scan(&version, &dirty)
		found := true
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			found = false
		case isUndefinedTable(err):
			found = false
		case err != nil:
			return fmt.Errorf("read the version of %s: %w", set.table, err)
		}
		if err := judgeVersion(set.table, found, version, dirty, newest); err != nil {
			return err
		}
	}
	return nil
}

// isUndefinedTable reports whether err is the PostgreSQL error 42P01.
func isUndefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}
