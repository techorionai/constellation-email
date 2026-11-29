//go:build integration

package services_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/techorionai/constellation-platform-go/eventtypes"

	"github.com/techorionai/constellation-email/api/openapi"
	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/resources/test/testserver"
)

// I1: startup. /readyz is 503 while the events service is not available, and
// 200 after the manifest and the event types are published. Identity has the
// manifest of the app email. The events catalog has the 6 types of the email
// service.
func TestI1_Startup(t *testing.T) {
	// A proxy that is stopped makes the events service not available.
	proxy := env.NewTCPProxy(t, env.EventsAddr)
	proxy.Stop()
	srv := env.Start(t, testserver.WithConfigure(func(c *config.Config) { c.Events.URL = "http://" + proxy.Addr() }))
	if got := srv.Ready(); got != http.StatusServiceUnavailable {
		t.Fatalf("/readyz before the registration = %d, want 503", got)
	}
	if resp, err := http.Get(srv.AdminURL + "/livez"); err != nil || resp.StatusCode != http.StatusOK { //nolint:gosec,noctx // A test.
		t.Fatalf("/livez: %v", err)
	} else {
		_ = resp.Body.Close()
	}

	if err := proxy.Start(); err != nil {
		t.Fatal(err)
	}
	srv.WaitReady(t)

	// Identity knows the manifest: a token for the audience email with the
	// scopes of the roles exists.
	if tok := adminToken(t); tok == "" {
		t.Fatal("no token")
	}
	if resp := srv.Do(t, http.MethodGet, "/v1/templates", adminToken(t), nil); resp.Status != http.StatusOK {
		t.Fatalf("the API answers %d after the start", resp.Status)
	}
	reg, err := eventtypes.Load(openapi.Files, openapi.EmailEventTypesPath)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, name := range reg.Types() {
		want[name] = true
	}
	catalog := env.DoEvents(t, "/v1/event-types?app=email")
	var page struct {
		Items []struct {
			Type   string `json:"type"`
			App    string `json:"app"`
			Source string `json:"source"`
		} `json:"items"`
	}
	catalog.JSON(t, &page)
	if len(page.Items) != 7 || len(want) != 7 {
		t.Fatalf("catalog = %+v, want 7 types", page.Items)
	}
	for _, it := range page.Items {
		if !want[it.Type] || it.App != "email" || it.Source != "/email" {
			t.Errorf("unexpected catalog item %+v", it)
		}
	}
}

// I10: two instances start at the same time on one database. Each set of
// migrations runs one time. Both are ready.
func TestI10_ConcurrentStart(t *testing.T) {
	db := env.NewDB(t)
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
		srvs []*testserver.Server
	)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srv, err := env.StartE(t, testserver.WithDB(db))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			srvs = append(srvs, srv)
		}()
	}
	wg.Wait()
	for _, srv := range srvs {
		t.Cleanup(srv.Stop)
	}
	if len(errs) > 0 || len(srvs) != 2 {
		t.Fatalf("start errors: %v", errs)
	}
	for _, srv := range srvs {
		srv.WaitReady(t)
	}
	pool := db.Pool(t)
	for _, table := range []string{"platform_outbox_schema_migrations", "platform_audit_outbox_schema_migrations", "schema_migrations"} {
		assertOneMigration(t, pool, table)
	}
	token := adminToken(t)
	for _, srv := range srvs {
		if resp := srv.Do(t, http.MethodGet, "/v1/templates", token, nil); resp.Status != http.StatusOK {
			t.Fatalf("status = %d", resp.Status)
		}
	}
}

// assertOneMigration checks that the migrations table has one row for the
// current version, and that the version is not dirty.
func assertOneMigration(t *testing.T, pool *pgxpool.Pool, table string) {
	t.Helper()
	var n int
	var dirty bool
	err := pool.QueryRow(context.Background(), `SELECT count(*), coalesce(bool_or(dirty), false) FROM `+table).Scan(&n, &dirty)
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	if n != 1 || dirty {
		t.Fatalf("%s has %d rows, dirty = %v", table, n, dirty)
	}
}

// I11: the retention job of the audit outbox deletes the published rows. The
// templates, the sender rules, and the suppressions stay.
func TestI11_Retention(t *testing.T) {
	_, audits := readers(t)
	first := started(t)
	token := adminToken(t)
	mustCreateTemplate(t, first, token, "retention-one")
	if resp := createRule(t, first, token, "helpdesk", "domain", "retention.example"); resp.Status != http.StatusCreated {
		t.Fatalf("rule: %d %s", resp.Status, resp.Body)
	}
	if resp := createSuppression(t, first, token, "retention@example.com"); resp.Status != http.StatusCreated {
		t.Fatalf("suppression: %d %s", resp.Status, resp.Body)
	}
	audits.WaitEvents(3)
	waitCount(t, first, 3, `SELECT count(*) FROM platform_audit_outbox WHERE published_at IS NOT NULL`)
	first.Stop()
	// Stop returns after the shutdown. Show that the first instance does not
	// serve any more, so that it cannot run the retention job in the second
	// part of the test.
	for i := 0; first.Ready() != 0; i++ {
		if i == 100 {
			t.Fatal("the first instance still serves after Stop")
		}
		time.Sleep(100 * time.Millisecond)
	}

	// The second instance has a period of 1 second for the audit outbox job and
	// an interval of 1 minute. The job can skip the first tick, so the next
	// tick runs after one more interval. The wait below is longer than 2
	// intervals.
	second := env.Start(t, testserver.WithDB(first.DB), testserver.WithConfigure(func(c *config.Config) {
		// The interval has the smallest value of 1 minute. The first tick runs
		// after a random wait of 1/10 of the interval.
		c.Retention.AuditOutbox.Period, c.Retention.AuditOutbox.Interval = time.Second, time.Minute
	}))
	second.WaitReady(t)
	waitCountWithin(t, 150*time.Second, second, 0, `SELECT count(*) FROM platform_audit_outbox`)
	for table, want := range map[string]int{"templates": 1, "sender_rules": 1, "suppressions": 1} {
		if n := count(t, second, `SELECT count(*) FROM `+table); n != want {
			t.Fatalf("%s rows = %d, want %d", table, n, want)
		}
	}
}
