//go:build integration

package services_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"hash/crc32"
	"hash/fnv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	auditpg "github.com/techorionai/constellation-platform-go/audit/postgres"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	platformconfig "github.com/techorionai/constellation-platform-go/config"
	"github.com/techorionai/constellation-platform-go/migrate"
	outboxpg "github.com/techorionai/constellation-platform-go/outbox/postgres"
	"github.com/techorionai/constellation-platform-go/secrets"
	secretspg "github.com/techorionai/constellation-platform-go/secrets/postgres"

	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/services"
	"github.com/techorionai/constellation-email/resources/test/testserver"
)

// platformLockKey is the key of the lock of migrate.Run for a migration set.
func platformLockKey(table string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("constellation:migrate:" + table))
	return int64(h.Sum64()) //nolint:gosec // the hash value is the key
}

// migrateLockKey is the key of the lock of golang-migrate for a version table.
func migrateLockKey(db testserver.DB, table string) int64 {
	sum := crc32.ChecksumIEEE([]byte(strings.Join([]string{"public", table, db.Name}, "\x00")))
	return int64(sum * uint32(1486364155))
}

// holdAdvisory takes the advisory locks in another session and keeps them until
// the end of the test. It checks that PostgreSQL shows each lock as granted.
func holdAdvisory(t *testing.T, db testserver.DB, keys ...int64) {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Pool(t).Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	for _, k := range keys {
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, k); err != nil {
			t.Fatal(err)
		}
		var n int
		err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND granted AND ((classid::bigint << 32) | objid::bigint) = $1`, k).Scan(&n)
		if err != nil || n != 1 {
			t.Fatalf("the lock %d is not held: count = %d, error = %v", k, n, err)
		}
	}
	t.Cleanup(func() { _, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock_all()`) })
}

// holdTable locks a table in another session until release is called or the
// test ends.
func holdTable(t *testing.T, db testserver.DB, table string) (release func()) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Pool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE `+table+` IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	var once bool
	release = func() {
		if !once {
			once = true
			_ = tx.Rollback(ctx)
		}
	}
	t.Cleanup(release)
	return release
}

// limited returns the CLI config with the limits of a subcommand.
func limited(t *testing.T, db testserver.DB, timeout time.Duration) config.SenderRulesCLI {
	t.Helper()
	cli := rulesCLI(db)
	var err error
	if cli.Database, err = config.WithCLILimits(cli.Database, timeout); err != nil {
		t.Fatal(err)
	}
	return cli
}

func noDirty(t *testing.T, db testserver.DB) {
	t.Helper()
	pool := db.Pool(t)
	for _, table := range []string{outboxpg.MigrationsTable, auditpg.MigrationsTable, secretspg.MigrationsTable, migrate.DefaultName} {
		var dirty bool
		if err := pool.QueryRow(context.Background(), `SELECT dirty FROM `+table).Scan(&dirty); err != nil || dirty {
			t.Fatalf("%s: dirty = %v, error = %v", table, dirty, err)
		}
	}
}

func isLimitError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "57014")
}

// I1: the CLI completes when another session holds both migration locks of the
// own set.
func TestIssue16_I1_MigrationLocksHeld(t *testing.T) {
	db := env.NewDB(t)
	migrated(t, db)
	holdAdvisory(t, db, platformLockKey(migrate.DefaultName), migrateLockKey(db, migrate.DefaultName))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	rule, existed, err := services.CreateSenderRule(ctx, limited(t, db, 3*time.Second), domain.NewSenderRuleInput{App: "pager", Kind: "domain", Value: "example.com"})
	if err != nil || existed || rule.ID == "" {
		t.Fatalf("create: existed = %v, error = %v", existed, err)
	}
	if elapsed := time.Since(start); elapsed >= 3*time.Second {
		t.Fatalf("elapsed = %s", elapsed)
	}
	if got := ruleCount(t, db, "pager"); got != 1 {
		t.Fatalf("rows = %d", got)
	}
	var audits int
	if err := db.Pool(t).QueryRow(context.Background(), `SELECT count(*) FROM `+auditpg.Table).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit rows = %d, error = %v", audits, err)
	}
}

// I2: a new database. The CLI stops with a pending error and creates nothing.
func TestIssue16_I2_PendingSet(t *testing.T) {
	db := env.NewDB(t)
	_, _, err := services.CreateSenderRule(context.Background(), rulesCLI(db), domain.NewSenderRuleInput{App: "pager", Kind: "domain", Value: "example.com"})
	var pending *services.MigrationPendingError
	if !errors.As(err, &pending) || pending.Set != outboxpg.MigrationsTable {
		t.Fatalf("error = %v", err)
	}
	var tables int
	if err := db.Pool(t).QueryRow(context.Background(), `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("tables = %d, error = %v", tables, err)
	}
	migrated(t, db)
	noDirty(t, db)
	if _, existed, err := services.CreateSenderRule(context.Background(), rulesCLI(db), domain.NewSenderRuleInput{App: "pager", Kind: "domain", Value: "example.com"}); err != nil || existed {
		t.Fatalf("create after the migrations: existed = %v, error = %v", existed, err)
	}
}

// I3: a dirty version stops the CLI. The version table does not change.
func TestIssue16_I3_DirtySet(t *testing.T) {
	db := env.NewDB(t)
	migrated(t, db)
	pool := db.Pool(t)
	var version int64
	if err := pool.QueryRow(context.Background(), `UPDATE schema_migrations SET dirty = true RETURNING version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	_, _, err := services.CreateSenderRule(context.Background(), rulesCLI(db), domain.NewSenderRuleInput{App: "pager", Kind: "domain", Value: "example.com"})
	var dirty *services.MigrationDirtyError
	if !errors.As(err, &dirty) || dirty.Set != migrate.DefaultName || dirty.Version != version {
		t.Fatalf("error = %v", err)
	}
	var v int64
	var d bool
	if err := pool.QueryRow(context.Background(), `SELECT version, dirty FROM schema_migrations`).Scan(&v, &d); err != nil || v != version || !d {
		t.Fatalf("version = %d, dirty = %v, error = %v", v, d, err)
	}
	if got := ruleCount(t, db, "pager"); got != 0 {
		t.Fatalf("rows = %d", got)
	}
}

// I4: a table lock stops the command at the step "command" with a limit error.
func TestIssue16_I4_TableLock(t *testing.T) {
	db := env.NewDB(t)
	migrated(t, db)
	release := holdTable(t, db, "sender_rules")
	steps := &services.Steps{}
	ctx, cancel := context.WithTimeout(services.ContextWithSteps(context.Background(), steps), 3*time.Second)
	defer cancel()
	start := time.Now()
	_, _, err := services.CreateSenderRule(ctx, limited(t, db, 3*time.Second), domain.NewSenderRuleInput{App: "pager", Kind: "domain", Value: "example.com"})
	if !isLimitError(err) || steps.Current() != "command" {
		t.Fatalf("error = %v, step = %s", err, steps.Current())
	}
	if elapsed := time.Since(start); elapsed >= 6*time.Second {
		t.Fatalf("elapsed = %s", elapsed)
	}
	release()
	migrated(t, db)
	noDirty(t, db)
}

// I5: the migrations of serve are the same as before. The server pool has no
// lock_timeout and no statement_timeout.
func TestIssue16_I5_ServeMigrations(t *testing.T) {
	db := env.NewDB(t)
	migrated(t, db)
	noDirty(t, db)
	if migrate.DefaultLockTimeout != 10*time.Minute {
		t.Fatalf("DefaultLockTimeout = %s", migrate.DefaultLockTimeout)
	}
	client, err := clientpg.New(context.Background(), rulesCLI(db).Database)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for _, name := range []string{"lock_timeout", "statement_timeout"} {
		var got string
		if err := client.Pool.QueryRow(context.Background(), `SHOW `+name).Scan(&got); err != nil || got != "0" {
			t.Fatalf("%s = %q, error = %v", name, got, err)
		}
	}
	limitedClient, err := clientpg.New(context.Background(), limited(t, db, 3*time.Second).Database)
	if err != nil {
		t.Fatal(err)
	}
	defer limitedClient.Close()
	var got string
	if err := limitedClient.Pool.QueryRow(context.Background(), `SHOW lock_timeout`).Scan(&got); err != nil || got != "3s" {
		t.Fatalf("limited lock_timeout = %q, error = %v", got, err)
	}
}

func secretsCLIFor(t *testing.T, db testserver.DB, timeout time.Duration) config.SecretsCLI {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	cli := config.SecretsCLI{Secrets: secrets.Config{MasterKey: platformconfig.Secret(base64.StdEncoding.EncodeToString(key)), MasterKeyID: "test"}}
	var err error
	if cli.Database, err = config.WithCLILimits(rulesCLI(db).Database, timeout); err != nil {
		t.Fatal(err)
	}
	return cli
}

// I6: the secrets commands complete with the migration locks held. A lock on the
// secrets table stops them at the step "command".
func TestIssue16_I6_Secrets(t *testing.T) {
	db := env.NewDB(t)
	migrated(t, db)
	cli := secretsCLIFor(t, db, 3*time.Second)
	holdAdvisory(t, db, platformLockKey(migrate.DefaultName), migrateLockKey(db, migrate.DefaultName),
		platformLockKey(secretspg.MigrationsTable), migrateLockKey(db, secretspg.MigrationsTable))
	if err := services.PutSecret(context.Background(), cli, "smtp/password", []byte("value-one")); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := services.DeleteSecret(context.Background(), cli, "smtp/password"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	release := holdTable(t, db, "platform_secrets")
	for name, call := range map[string]func(ctx context.Context) error{
		"put": func(ctx context.Context) error {
			return services.PutSecret(ctx, cli, "smtp/password", []byte("value-two"))
		},
		"delete": func(ctx context.Context) error { return services.DeleteSecret(ctx, cli, "smtp/password") },
	} {
		steps := &services.Steps{}
		ctx, cancel := context.WithTimeout(services.ContextWithSteps(context.Background(), steps), 3*time.Second)
		start := time.Now()
		err := call(ctx)
		cancel()
		if !isLimitError(err) || steps.Current() != "command" || time.Since(start) >= 6*time.Second {
			t.Fatalf("%s: error = %v, step = %s, elapsed = %s", name, err, steps.Current(), time.Since(start))
		}
	}
	release()
	var n int
	if err := db.Pool(t).QueryRow(context.Background(), `SELECT count(*) FROM platform_secrets`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("secret rows = %d, error = %v", n, err)
	}
}
