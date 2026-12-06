//go:build integration

package services_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	platformconfig "github.com/techorionai/constellation-platform-go/config"

	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/services"
	"github.com/techorionai/constellation-email/resources/test/testserver"
)

func rulesCLI(db testserver.DB) config.SenderRulesCLI {
	var cli config.SenderRulesCLI
	cli.Database.URL, cli.Database.Database, cli.Database.MaxConns, cli.Database.ConnectTimeout = db.URL, db.Name, 4, 5*time.Second
	return cli
}

// migrated runs the migrations of the service. The CLI subcommands do not run them.
func migrated(t *testing.T, db testserver.DB) {
	t.Helper()
	cli := rulesCLI(db)
	client, err := clientpg.New(context.Background(), cli.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := services.RunMigrations(context.Background(), client); err != nil {
		t.Fatal(err)
	}
}

func ruleCount(t *testing.T, db testserver.DB, app string) int {
	t.Helper()
	pool := db.Pool(t)
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM sender_rules WHERE app = $1`, app).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// I1, I2, I4, I5, I6: create, create again, list, delete, and delete again.
func TestSenderRulesCLI_I1_I2_I4_I5_I6(t *testing.T) {
	_, audits := readers(t)
	db := env.NewDB(t)
	srv := started(t, testserver.WithDB(db)) // runs the relay, so the entries reach the stream
	ctx := context.Background()
	cli := rulesCLI(db)

	// I1
	in := domain.NewSenderRuleInput{App: "helpdesk", Kind: "address", Value: "Support@Example.com"}
	rule, existed, err := services.CreateSenderRule(ctx, cli, in)
	if err != nil || existed {
		t.Fatalf("create: existed = %v, error = %v", existed, err)
	}
	if got := count(t, srv, `SELECT count(*) FROM sender_rules WHERE id = $1 AND value = 'support@example.com'`, rule.ID); got != 1 {
		t.Fatal("the row has no lower case value")
	}
	entries := audited(t, audits, 1)
	if got := joined(actions(entries)); got != "email:sender_rule:create=success" {
		t.Fatalf("audit = %s", got)
	}
	if entries[0].Actor != "operator" || entries[0].Entry.Details["origin"] != "cli" {
		t.Fatalf("entry = %+v", entries[0])
	}

	// I2
	again, existed, err := services.CreateSenderRule(ctx, cli, in)
	if err != nil || !existed || again.ID != rule.ID {
		t.Fatalf("second create: id = %q, existed = %v, error = %v", again.ID, existed, err)
	}
	noMoreAudit(t, audits, 1)

	// I4
	rules, err := services.ListSenderRules(ctx, cli, "helpdesk")
	if err != nil || len(rules) != 1 || rules[0].ID != rule.ID {
		t.Fatalf("list = %+v, error = %v", rules, err)
	}

	// I5
	if err := services.DeleteSenderRule(ctx, cli, rule.ID); err != nil {
		t.Fatal(err)
	}
	if got := ruleCount(t, db, "helpdesk"); got != 0 {
		t.Fatalf("rows = %d, want 0", got)
	}
	entries = audited(t, audits, 2)
	if entries[1].Entry.Action != "email:sender_rule:delete" || entries[1].Actor != "operator" || entries[1].Entry.Details["origin"] != "cli" {
		t.Fatalf("entry = %+v", entries[1])
	}

	// I6
	err = services.DeleteSenderRule(ctx, cli, "0190a8c0-0000-7000-8000-000000000000")
	if p, ok := apperrors.AsProblem(err); !ok || p.Status != http.StatusNotFound {
		t.Fatalf("delete of an unknown ID: error = %v", err)
	}
}

// I3: an invalid input gives a validation error and no row.
func TestSenderRulesCLI_I3_Validation(t *testing.T) {
	db := env.NewDB(t)
	migrated(t, db)
	cli := rulesCLI(db)
	for _, in := range []domain.NewSenderRuleInput{
		{App: "helpdesk", Kind: "address", Value: "example.com"},
		{App: "helpdesk", Kind: "domain", Value: "a@example.com"},
	} {
		_, _, err := services.CreateSenderRule(context.Background(), cli, in)
		if _, ok := apperrors.AsValidationError(err); !ok {
			t.Fatalf("%+v: error = %v, want a validation error", in, err)
		}
	}
	if got := ruleCount(t, db, "helpdesk"); got != 0 {
		t.Fatalf("rows = %d, want 0", got)
	}
}

// I4a and I4b: list with no rules, and list with no app for two apps.
func TestSenderRulesCLI_I4a_I4b_List(t *testing.T) {
	db := env.NewDB(t)
	migrated(t, db)
	cli := rulesCLI(db)
	ctx := context.Background()
	rules, err := services.ListSenderRules(ctx, cli, "")
	if err != nil || len(rules) != 0 {
		t.Fatalf("empty list = %+v, error = %v", rules, err)
	}
	for _, app := range []string{"helpdesk", "pager"} {
		if _, _, err := services.CreateSenderRule(ctx, cli, domain.NewSenderRuleInput{App: app, Kind: "domain", Value: app + ".example.com"}); err != nil {
			t.Fatal(err)
		}
	}
	rules, err = services.ListSenderRules(ctx, cli, "")
	if err != nil || len(rules) != 2 {
		t.Fatalf("list of all apps = %+v, error = %v", rules, err)
	}
}

// I4c and I4d: more than 200 rules. The list reads all pages, and a create of
// an existing rule finds it on a later page.
func TestSenderRulesCLI_I4c_I4d_Pages(t *testing.T) {
	db := env.NewDB(t)
	cli := rulesCLI(db)
	ctx := context.Background()
	migrated(t, db)
	pool := db.Pool(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO sender_rules (id, app, kind, value, created_at)
		SELECT gen_random_uuid(), 'helpdesk', 'domain', 'd' || g || '.example.com', now() + g * interval '1 second'
		FROM generate_series(1, 201) AS g`); err != nil {
		t.Fatal(err)
	}
	rules, err := services.ListSenderRules(ctx, cli, "helpdesk")
	if err != nil || len(rules) != 201 {
		t.Fatalf("list = %d rules, error = %v", len(rules), err)
	}
	// d1 is the oldest rule, so it is on the second page.
	rule, existed, err := services.CreateSenderRule(ctx, cli, domain.NewSenderRuleInput{App: "helpdesk", Kind: "domain", Value: "D1.example.com"})
	if err != nil || !existed || rule.Value != "d1.example.com" {
		t.Fatalf("create of an old rule: rule = %+v, existed = %v, error = %v", rule, existed, err)
	}
	if got := ruleCount(t, db, "helpdesk"); got != 201 {
		t.Fatalf("rows = %d, want 201", got)
	}
}

// I6a: a database address with no server gives an error.
func TestSenderRulesCLI_I6a_NoDatabase(t *testing.T) {
	db := env.NewDB(t)
	cli := rulesCLI(db)
	cli.Database.URL = platformconfig.Secret("postgres://email:empass@127.0.0.1:1/" + db.Name + "?sslmode=disable")
	cli.Database.ConnectTimeout = 2 * time.Second
	if _, _, err := services.CreateSenderRule(context.Background(), cli, domain.NewSenderRuleInput{App: "a", Kind: "domain", Value: "example.com"}); err == nil {
		t.Fatal("create: no error")
	}
	if _, err := services.ListSenderRules(context.Background(), cli, ""); err == nil {
		t.Fatal("list: no error")
	}
}

// I7: a rule of the CLI lets the app send from the address.
func TestSenderRulesCLI_I7_Send(t *testing.T) {
	db := env.NewDB(t)
	srv := started(t, testserver.WithDB(db))
	from := "cli-" + token8(t) + "@" + okDomain
	body := contentRequest("i7-" + token8(t))
	body["from"] = from
	if _, _, err := services.CreateSenderRule(context.Background(), rulesCLI(db), domain.NewSenderRuleInput{App: "sender", Kind: "address", Value: from}); err != nil {
		t.Fatal(err)
	}
	resp := postMessage(t, srv, senderToken(t), body, "")
	if resp.Status != http.StatusAccepted {
		t.Fatalf("send after the rule: status = %d, body = %s", resp.Status, resp.Body)
	}
}

// R4: two creates of the same rule at the same time. Both succeed, one row
// exists, and both calls give the same rule ID. The loser takes the duplicate
// path or the lookup path, depending on the timing.
func TestSenderRulesCLI_ConcurrentCreate(t *testing.T) {
	db := env.NewDB(t)
	migrated(t, db)
	cli := rulesCLI(db)
	in := domain.NewSenderRuleInput{App: "helpdesk", Kind: "domain", Value: "example.org"}
	type result struct {
		rule domain.SenderRule
		err  error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			rule, _, err := services.CreateSenderRule(context.Background(), cli, in)
			results <- result{rule, err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil {
		t.Fatalf("errors = %v, %v", first.err, second.err)
	}
	if first.rule.ID != second.rule.ID {
		t.Fatalf("IDs differ: %s, %s", first.rule.ID, second.rule.ID)
	}
	if got := ruleCount(t, db, "helpdesk"); got != 1 {
		t.Fatalf("rows = %d, want 1", got)
	}
}
