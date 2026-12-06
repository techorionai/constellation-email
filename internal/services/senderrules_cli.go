package services

import (
	"context"
	"fmt"

	"github.com/techorionai/constellation-platform-go/audit"
	auditpg "github.com/techorionai/constellation-platform-go/audit/postgres"
	"github.com/techorionai/constellation-platform-go/auth"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	txpg "github.com/techorionai/constellation-platform-go/transaction/postgres"

	"github.com/techorionai/constellation-email/internal/adapters/postgres"
	"github.com/techorionai/constellation-email/internal/app/commands"
	"github.com/techorionai/constellation-email/internal/app/queries"
	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/domain"
)

// originCLI is the origin of the audit entries of the subcommands.
const originCLI = "cli"

// senderRulesCLI has the handlers that the sender-rules subcommands use.
type senderRulesCLI struct {
	create *commands.CreateSenderRuleHandler
	del    *commands.DeleteSenderRuleHandler
	list   *queries.ListSenderRulesHandler
}

// withSenderRules opens the database, checks the migrations, makes the handlers,
// and runs fn. The handlers are the same as the handlers of the API. The relay
// of a running service moves the audit entries to the audit stream.
func withSenderRules(ctx context.Context, cfg config.SenderRulesCLI, fn func(h senderRulesCLI) error) error {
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
	tx := txpg.NewTransactor(db.Pool)
	// The process runs one command and exits, so the refused limiter has no state to share between calls.
	refusals, err := commands.NewRefusals(commands.RefusalsDeps{
		Tx: tx, Writer: writer, Limiter: commands.NewRefusedLimiter(config.DefaultRefusedLimitPerMinute, nil),
	})
	if err != nil {
		return err
	}
	repo := postgres.NewSenderRules(db.Pool)
	deps := commands.SenderRuleDeps{
		Base: commands.Base{Tx: tx, Audit: writer, Refusals: refusals, ClientID: operatorActor},
		Repo: repo,
	}
	create, err := commands.NewCreateSenderRule(deps)
	if err != nil {
		return err
	}
	del, err := commands.NewDeleteSenderRule(deps)
	if err != nil {
		return err
	}
	return fn(senderRulesCLI{create: create, del: del, list: queries.NewListSenderRules(repo)})
}

// listAll reads all pages of the rules of an app. An empty app means all apps.
func (h senderRulesCLI) listAll(ctx context.Context, app string) ([]domain.SenderRule, error) {
	var all []domain.SenderRule
	token := ""
	for {
		res, err := h.list.Execute(ctx, queries.ListSenderRules{App: app, PageToken: token})
		if err != nil {
			return nil, err
		}
		all = append(all, res.Items...)
		if res.NextPageToken == "" {
			return all, nil
		}
		token = res.NextPageToken
	}
}

// find returns the rule with the app, the kind, and the value (in lower case).
func (h senderRulesCLI) find(ctx context.Context, in domain.NewSenderRuleInput) (domain.SenderRule, bool, error) {
	rules, err := h.listAll(ctx, in.App)
	if err != nil {
		return domain.SenderRule{}, false, err
	}
	for _, r := range rules {
		if r.App == in.App && r.Kind == in.Kind && r.Value == in.Value {
			return r, true, nil
		}
	}
	return domain.SenderRule{}, false, nil
}

// CreateSenderRule creates a sender rule. If the rule exists, it returns the
// rule and true, and it writes no audit entry for the duplicate. An invalid
// input gives a *apperrors.ValidationError.
func CreateSenderRule(ctx context.Context, cfg config.SenderRulesCLI, in domain.NewSenderRuleInput) (domain.SenderRule, bool, error) {
	var (
		rule    domain.SenderRule
		existed bool
	)
	err := withSenderRules(ctx, cfg, func(h senderRulesCLI) error {
		checked, v := in.Validate()
		if v == nil {
			if r, ok, err := h.find(ctx, checked); err != nil {
				return err
			} else if ok {
				rule, existed = r, true
				return nil
			}
		}
		r, err := h.create.Execute(ctx, commands.CreateSenderRule{Input: in, Principal: auth.Principal{}, Origin: originCLI})
		if p, ok := apperrors.AsProblem(err); ok && p.Code == commands.CodeSenderRuleExists {
			// Another process made the rule at the same time.
			found, ok, ferr := h.find(ctx, checked)
			if ferr != nil {
				return ferr
			}
			if ok {
				rule, existed = found, true
				return nil
			}
			return err
		}
		if err != nil {
			return err
		}
		rule = r
		return nil
	})
	return rule, existed, err
}

// ListSenderRules reads all rules of an app, or of all apps if app is empty.
func ListSenderRules(ctx context.Context, cfg config.SenderRulesCLI, app string) ([]domain.SenderRule, error) {
	var rules []domain.SenderRule
	err := withSenderRules(ctx, cfg, func(h senderRulesCLI) (err error) {
		rules, err = h.listAll(ctx, app)
		return err
	})
	return rules, err
}

// DeleteSenderRule deletes a rule. A rule that does not exist gives a
// *apperrors.ProblemError with the code sender_rule_not_found.
func DeleteSenderRule(ctx context.Context, cfg config.SenderRulesCLI, id string) error {
	return withSenderRules(ctx, cfg, func(h senderRulesCLI) error {
		return h.del.Execute(ctx, commands.DeleteSenderRule{ID: id, Origin: originCLI})
	})
}
