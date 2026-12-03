package commands_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/auth"
	platformmock "github.com/techorionai/constellation-platform-go/resources/test/mock"

	"github.com/techorionai/constellation-email/internal/app/commands"
	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/senderrules"
	"github.com/techorionai/constellation-email/internal/ports/suppressions"
	"github.com/techorionai/constellation-email/internal/ports/templates"
)

var admin = auth.Principal{ID: "admin-1", Type: auth.PrincipalService}

// memory is an in-memory store for the 3 resources. It stands in for the ports
// in unit tests. The integration tests use PostgreSQL.
type memory struct {
	templates map[string]domain.Template
	rules     map[string]domain.SenderRule
	sups      map[string]domain.Suppression
}

func newMemory() *memory {
	return &memory{
		templates: map[string]domain.Template{}, rules: map[string]domain.SenderRule{}, sups: map[string]domain.Suppression{},
	}
}

type tplRepo struct{ m *memory }

func (r tplRepo) Insert(_ context.Context, t domain.Template) error {
	for _, o := range r.m.templates {
		if o.Key == t.Key {
			return templates.ErrKeyTaken
		}
	}
	r.m.templates[t.ID] = t
	return nil
}

func (r tplRepo) GetForUpdate(ctx context.Context, id string) (domain.Template, error) {
	return r.Get(ctx, id)
}

func (r tplRepo) Update(_ context.Context, t domain.Template) error {
	r.m.templates[t.ID] = t
	return nil
}

func (r tplRepo) Delete(_ context.Context, id string) (domain.Template, error) {
	t, ok := r.m.templates[id]
	if !ok {
		return domain.Template{}, templates.ErrNotFound
	}
	delete(r.m.templates, id)
	return t, nil
}

func (r tplRepo) Get(_ context.Context, id string) (domain.Template, error) {
	t, ok := r.m.templates[id]
	if !ok {
		return domain.Template{}, templates.ErrNotFound
	}
	return t, nil
}

func (r tplRepo) GetByKey(_ context.Context, key string) (domain.Template, error) {
	for _, t := range r.m.templates {
		if t.Key == key {
			return t, nil
		}
	}
	return domain.Template{}, templates.ErrNotFound
}

func (tplRepo) List(context.Context, *templates.Cursor, int) ([]domain.Template, error) {
	return nil, nil
}
func (tplRepo) Unavailable(error) bool { return false }

type ruleRepo struct{ m *memory }

func (r ruleRepo) Insert(_ context.Context, s domain.SenderRule) error {
	for _, o := range r.m.rules {
		if o.App == s.App && o.Kind == s.Kind && o.Value == s.Value {
			return senderrules.ErrExists
		}
	}
	r.m.rules[s.ID] = s
	return nil
}

func (r ruleRepo) Delete(_ context.Context, id string) (domain.SenderRule, error) {
	s, ok := r.m.rules[id]
	if !ok {
		return domain.SenderRule{}, senderrules.ErrNotFound
	}
	delete(r.m.rules, id)
	return s, nil
}

func (r ruleRepo) List(_ context.Context, f senderrules.Filter, _ *senderrules.Cursor, _ int) ([]domain.SenderRule, error) {
	var out []domain.SenderRule
	for _, rule := range r.m.rules {
		if f.App == "" || rule.App == f.App {
			out = append(out, rule)
		}
	}
	return out, nil
}
func (ruleRepo) Unavailable(error) bool { return false }

type supRepo struct{ m *memory }

func (r supRepo) Insert(_ context.Context, s domain.Suppression) error {
	for _, o := range r.m.sups {
		if domain.AddressKey(o.Address) == domain.AddressKey(s.Address) {
			return suppressions.ErrExists
		}
	}
	r.m.sups[s.ID] = s
	return nil
}

func (r supRepo) Delete(_ context.Context, id string) (domain.Suppression, error) {
	s, ok := r.m.sups[id]
	if !ok {
		return domain.Suppression{}, suppressions.ErrNotFound
	}
	delete(r.m.sups, id)
	return s, nil
}

func (r supRepo) FindByAddress(_ context.Context, a string) (domain.Suppression, error) {
	for _, s := range r.m.sups {
		if domain.AddressKey(s.Address) == a {
			return s, nil
		}
	}
	return domain.Suppression{}, suppressions.ErrNotFound
}

func (supRepo) List(context.Context, suppressions.Filter, *suppressions.Cursor, int) ([]domain.Suppression, error) {
	return nil, nil
}
func (supRepo) Unavailable(error) bool { return false }

type fixture struct {
	mem    *memory
	tx     *platformmock.Transactor
	audit  *platformmock.AuditWriter
	notify int

	createTemplate    *commands.CreateTemplateHandler
	updateTemplate    *commands.UpdateTemplateHandler
	deleteTemplate    *commands.DeleteTemplateHandler
	createRule        *commands.CreateSenderRuleHandler
	deleteRule        *commands.DeleteSenderRuleHandler
	createSuppression *commands.CreateSuppressionHandler
	deleteSuppression *commands.DeleteSuppressionHandler
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{mem: newMemory(), tx: &platformmock.Transactor{}, audit: &platformmock.AuditWriter{}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := func() time.Time { return time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC) }
	refusals, err := commands.NewRefusals(commands.RefusalsDeps{
		Tx: f.tx, Writer: f.audit, Limiter: commands.NewRefusedLimiter(60, nil), NotifyAudit: func() { f.notify++ }, Log: log, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	base := commands.Base{Tx: f.tx, Audit: f.audit, Refusals: refusals, NotifyAudit: func() { f.notify++ }, Log: log, Now: now}
	td := commands.TemplateDeps{Base: base, Repo: tplRepo{f.mem}}
	rd := commands.SenderRuleDeps{Base: base, Repo: ruleRepo{f.mem}}
	sd := commands.SuppressionDeps{Base: base, Repo: supRepo{f.mem}}
	mustNil := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	var e error
	f.createTemplate, e = commands.NewCreateTemplate(td)
	mustNil(e)
	f.updateTemplate, e = commands.NewUpdateTemplate(td)
	mustNil(e)
	f.deleteTemplate, e = commands.NewDeleteTemplate(td)
	mustNil(e)
	f.createRule, e = commands.NewCreateSenderRule(rd)
	mustNil(e)
	f.deleteRule, e = commands.NewDeleteSenderRule(rd)
	mustNil(e)
	f.createSuppression, e = commands.NewCreateSuppression(sd)
	mustNil(e)
	f.deleteSuppression, e = commands.NewDeleteSuppression(sd)
	mustNil(e)
	return f
}

func str(s string) *string { return &s }

// U12: the audit entries. The details have the IDs and the reasons. They never
// have an address, and a refused entry has no field of the request body. A table
// check of the 7 write operations gives the action, the target type, the target
// ID, and the result of decision D7.
func TestU12_AuditEntries(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	tpl, err := f.createTemplate.Execute(ctx, commands.CreateTemplate{
		Input:     domain.NewTemplateInput{Key: "welcome", Subject: "Hi", Text: "Hello", HTML: str("<p>x</p>")},
		Principal: admin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.updateTemplate.Execute(ctx, commands.UpdateTemplate{
		ID: tpl.ID, Input: domain.UpdateTemplateInput{HTML: str("")}, Principal: admin,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.deleteTemplate.Execute(ctx, commands.DeleteTemplate{ID: tpl.ID, Principal: admin}); err != nil {
		t.Fatal(err)
	}
	addrRule, err := f.createRule.Execute(ctx, commands.CreateSenderRule{
		Input: domain.NewSenderRuleInput{App: "helpdesk", Kind: domain.KindAddress, Value: "Secret@Example.com"}, Principal: admin,
	})
	if err != nil {
		t.Fatal(err)
	}
	domRule, err := f.createRule.Execute(ctx, commands.CreateSenderRule{
		Input: domain.NewSenderRuleInput{App: "helpdesk", Kind: domain.KindDomain, Value: "example.com"}, Principal: admin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.deleteRule.Execute(ctx, commands.DeleteSenderRule{ID: addrRule.ID, Principal: admin}); err != nil {
		t.Fatal(err)
	}
	sup, err := f.createSuppression.Execute(ctx, commands.CreateSuppression{
		Input: domain.NewSuppressionInput{Address: "Person@Example.com"}, Principal: admin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.deleteSuppression.Execute(ctx, commands.DeleteSuppression{ID: sup.ID, Principal: admin}); err != nil {
		t.Fatal(err)
	}

	type want struct{ action, target, id string }
	wants := []want{
		{"email:template:create", "template", tpl.ID},
		{"email:template:update", "template", tpl.ID},
		{"email:template:delete", "template", tpl.ID},
		{"email:sender_rule:create", "sender_rule", addrRule.ID},
		{"email:sender_rule:create", "sender_rule", domRule.ID},
		{"email:sender_rule:delete", "sender_rule", addrRule.ID},
		{"email:suppression:create", "suppression", sup.ID},
		{"email:suppression:delete", "suppression", sup.ID},
	}
	entries := f.audit.Entries()
	if len(entries) != len(wants) {
		t.Fatalf("entries = %d, want %d", len(entries), len(wants))
	}
	for i, w := range wants {
		e := entries[i]
		if e.Action != w.action || e.Result != audit.Success || e.Target == nil || e.Target.Type != w.target || e.Target.ID != w.id {
			t.Errorf("entry %d = %+v, want %+v with the result success", i, e, w)
		}
		raw, _ := json.Marshal(e)
		if strings.Contains(strings.ToLower(string(raw)), "@") {
			t.Errorf("entry %d has an address: %s", i, raw)
		}
	}
	// The details of D7.
	if d := entries[0].Details; d["key"] != "welcome" {
		t.Errorf("template create details = %v", d)
	}
	if d := entries[1].Details; d["templateId"] != tpl.ID || strings.Join(toStrings(d["changedFields"]), ",") != "html" {
		t.Errorf("template update details = %v", d)
	}
	if d := entries[2].Details; d["templateId"] != tpl.ID || d["key"] != "welcome" {
		t.Errorf("template delete details = %v", d)
	}
	if d := entries[3].Details; d["ruleId"] != addrRule.ID || d["app"] != "helpdesk" || d["kind"] != "address" || d["value"] != nil {
		t.Errorf("address rule details = %v", d)
	}
	if d := entries[4].Details; d["ruleId"] != domRule.ID || d["kind"] != "domain" || d["value"] != "example.com" {
		t.Errorf("domain rule details = %v", d)
	}
	if d := entries[6].Details; d["suppressionId"] != sup.ID || d["reason"] != "manual" || len(d) != 2 {
		t.Errorf("suppression details = %v", d)
	}

	// A refused create gives one invalid entry that has no field of the body.
	before := len(f.audit.Entries())
	_, err = f.createSuppression.Execute(ctx, commands.CreateSuppression{
		Input: domain.NewSuppressionInput{Address: "secret-value-not-an-address"}, Principal: admin,
	})
	if _, ok := apperrors.AsValidationError(err); !ok {
		t.Fatalf("error = %v, want a validation error", err)
	}
	refused := f.audit.Entries()[before:]
	if len(refused) != 1 || refused[0].Result != audit.Invalid || refused[0].Action != "email:suppression:create" {
		t.Fatalf("refused entries = %+v", refused)
	}
	raw, _ := json.Marshal(refused[0])
	if strings.Contains(string(raw), "secret-value") {
		t.Errorf("the refused entry has a value of the request: %s", raw)
	}
}

func toStrings(v any) []string {
	items, _ := v.([]string)
	return items
}

// A create with a duplicate key, a duplicate rule, a duplicate address, and a
// delete of a missing resource each give the code of the contract and one
// invalid entry. An update with no field gives 400 empty_update.
func TestRefusalsAndCodes(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	in := domain.NewTemplateInput{Key: "k", Subject: "s", Text: "t"}
	if _, err := f.createTemplate.Execute(ctx, commands.CreateTemplate{Input: in, Principal: admin}); err != nil {
		t.Fatal(err)
	}
	check := func(name string, err error, status int, code string) {
		t.Helper()
		pe, ok := apperrors.AsProblem(err)
		if !ok || pe.Status != status || pe.Code != code {
			t.Errorf("%s: error = %v, want %d %s", name, err, status, code)
		}
	}
	_, err := f.createTemplate.Execute(ctx, commands.CreateTemplate{Input: in, Principal: admin})
	check("duplicate key", err, 409, "template_key_taken")
	rule := domain.NewSenderRuleInput{App: "a", Kind: domain.KindDomain, Value: "example.com"}
	if _, err := f.createRule.Execute(ctx, commands.CreateSenderRule{Input: rule, Principal: admin}); err != nil {
		t.Fatal(err)
	}
	_, err = f.createRule.Execute(ctx, commands.CreateSenderRule{Input: rule, Principal: admin})
	check("duplicate rule", err, 409, "sender_rule_exists")
	sup := domain.NewSuppressionInput{Address: "a@example.com"}
	if _, err := f.createSuppression.Execute(ctx, commands.CreateSuppression{Input: sup, Principal: admin}); err != nil {
		t.Fatal(err)
	}
	_, err = f.createSuppression.Execute(ctx, commands.CreateSuppression{Input: domain.NewSuppressionInput{Address: "A@EXAMPLE.com"}, Principal: admin})
	check("duplicate address", err, 409, "suppression_exists")
	check("delete template", f.deleteTemplate.Execute(ctx, commands.DeleteTemplate{ID: "missing", Principal: admin}), 404, "template_not_found")
	check("delete rule", f.deleteRule.Execute(ctx, commands.DeleteSenderRule{ID: "missing", Principal: admin}), 404, "sender_rule_not_found")
	check("delete suppression", f.deleteSuppression.Execute(ctx, commands.DeleteSuppression{ID: "missing", Principal: admin}), 404, "suppression_not_found")
	_, err = f.updateTemplate.Execute(ctx, commands.UpdateTemplate{ID: "missing", Input: domain.UpdateTemplateInput{}, Principal: admin})
	check("empty update", err, 400, "empty_update")
	_, err = f.updateTemplate.Execute(ctx, commands.UpdateTemplate{ID: "missing", Input: domain.UpdateTemplateInput{Text: str("x")}, Principal: admin})
	check("update of a missing template", err, 404, "template_not_found")

	for _, e := range f.audit.Entries() {
		if e.Result == audit.Success && !strings.HasPrefix(e.Action, "email:") {
			t.Errorf("entry %+v", e)
		}
	}
}

// The limit of the refused entries for each principal drops the entries over the
// limit.
func TestRefusedLimiter(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	l := commands.NewRefusedLimiter(2, func() time.Time { return now })
	first, second, third := l.Allow("p"), l.Allow("p"), l.Allow("p")
	if !first || !second || third {
		t.Fatal("the third entry in the window must be refused")
	}
	if !l.Allow("q") {
		t.Fatal("another principal has its own window")
	}
	now = now.Add(61 * time.Second)
	if !l.Allow("p") {
		t.Fatal("a new window must allow an entry")
	}
}

// U5: the create and delete commands add details.origin only if Origin is set.
func TestU5_RuleOrigin(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	cli, err := f.createRule.Execute(ctx, commands.CreateSenderRule{
		Input: domain.NewSenderRuleInput{App: "helpdesk", Kind: domain.KindDomain, Value: "cli.example.com"}, Origin: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	api, err := f.createRule.Execute(ctx, commands.CreateSenderRule{
		Input: domain.NewSenderRuleInput{App: "helpdesk", Kind: domain.KindDomain, Value: "api.example.com"}, Principal: admin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.deleteRule.Execute(ctx, commands.DeleteSenderRule{ID: cli.ID, Origin: "cli"}); err != nil {
		t.Fatal(err)
	}
	if err := f.deleteRule.Execute(ctx, commands.DeleteSenderRule{ID: api.ID, Principal: admin}); err != nil {
		t.Fatal(err)
	}
	entries := f.audit.Entries()
	if len(entries) != 4 {
		t.Fatalf("entries = %d, want 4", len(entries))
	}
	for i, wantOrigin := range []string{"cli", "", "cli", ""} {
		got, has := entries[i].Details["origin"]
		if wantOrigin == "" && has {
			t.Errorf("entry %d: origin = %v, want no key", i, got)
		}
		if wantOrigin != "" && got != wantOrigin {
			t.Errorf("entry %d: origin = %v, want %q", i, got, wantOrigin)
		}
	}
}
