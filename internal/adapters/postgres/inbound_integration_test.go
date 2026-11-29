//go:build integration

package postgres_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/techorionai/constellation-platform-go/resources/test/containers"

	"github.com/techorionai/constellation-email/internal/adapters/postgres"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inbound"
	"github.com/techorionai/constellation-email/internal/ports/inbound/inboundtest"
)

func applyFile(t *testing.T, pool *pgxpool.Pool, name string) {
	t.Helper()
	sql, err := os.ReadFile("../../../migrations/" + name) //nolint:gosec // The name is a constant of the test.
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), string(sql)); err != nil {
		t.Fatalf("apply %s: %v", name, err)
	}
}

// I2: migration 0004 on a database that has the data of v0.2.0, and the contract
// suite of the store port with the PostgreSQL adapter. The old rows stay. S1 to S9
// pass.
func TestI2_InboundStoreContractSuite(t *testing.T) {
	ctx := context.Background()
	pg := containers.Postgres(t)
	newPool := func(t *testing.T) *pgxpool.Pool {
		t.Helper()
		url, _ := pg.NewDatabase(t)
		pool, err := pgxpool.New(ctx, string(url))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}

	// The data of v0.2.0 stays.
	old := newPool(t)
	for _, f := range []string{"0001_admin_resources.up.sql", "0002_messages.up.sql", "0003_provider_notifications.up.sql"} {
		applyFile(t, old, f)
	}
	if _, err := old.Exec(ctx, `INSERT INTO provider_notifications (provider, notification_id, received_at) VALUES ('ses', 'old-1', now())`); err != nil {
		t.Fatal(err)
	}
	applyFile(t, old, "0004_inbound_messages.up.sql")
	var n int
	if err := old.QueryRow(ctx, `SELECT count(*) FROM provider_notifications`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the old rows: %d, %v", n, err)
	}
	applyFile(t, old, "0004_inbound_messages.down.sql")
	if err := old.QueryRow(ctx, `SELECT count(*) FROM provider_notifications`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the old rows after the down migration: %d, %v", n, err)
	}

	inboundtest.Run(t, inboundtest.Harness{
		New: func(t *testing.T) inbound.Store {
			pool := newPool(t)
			for _, f := range []string{"0001_admin_resources.up.sql", "0002_messages.up.sql", "0003_provider_notifications.up.sql", "0004_inbound_messages.up.sql"} {
				applyFile(t, pool, f)
			}
			s := postgres.NewInbound(pool)
			rows[s] = pool
			return s
		},
		Row: func(t *testing.T, s inbound.Store, id string) (inboundtest.Row, bool) {
			t.Helper()
			var (
				r       inboundtest.Row
				code    *string
				state   string
				hasRaw  bool
				nextAtt time.Time
			)
			err := rows[s].QueryRow(ctx, `SELECT state, failure_code, attempts, next_attempt_at, raw IS NOT NULL FROM inbound_messages WHERE id = $1`, id).
				Scan(&state, &code, &r.Attempts, &nextAtt, &hasRaw)
			if err != nil {
				return inboundtest.Row{}, false
			}
			r.State, r.HasRaw, r.NextAttempt = domain.InboundState(state), hasRaw, nextAtt.UTC()
			if code != nil {
				r.FailureCode = *code
			}
			return r, true
		},
	})
}

// rows maps a store to its pool, so that the harness can read a row.
var rows = map[inbound.Store]*pgxpool.Pool{}
