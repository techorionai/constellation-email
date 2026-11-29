// Package services is the composition root. It makes all adapters and use
// cases and connects them.
package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	auditpg "github.com/techorionai/constellation-platform-go/audit/postgres"
	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/auth/clientcred"
	"github.com/techorionai/constellation-platform-go/auth/introspect"
	"github.com/techorionai/constellation-platform-go/auth/jwt"
	"github.com/techorionai/constellation-platform-go/clientinfo"
	"github.com/techorionai/constellation-platform-go/clients/events"
	"github.com/techorionai/constellation-platform-go/clients/identity"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	clientvk "github.com/techorionai/constellation-platform-go/clients/valkey"
	"github.com/techorionai/constellation-platform-go/decorators"
	"github.com/techorionai/constellation-platform-go/eventtypes"
	"github.com/techorionai/constellation-platform-go/health"
	healthpg "github.com/techorionai/constellation-platform-go/health/postgres"
	healthvk "github.com/techorionai/constellation-platform-go/health/valkey"
	"github.com/techorionai/constellation-platform-go/manifest"
	"github.com/techorionai/constellation-platform-go/migrate"
	migratepg "github.com/techorionai/constellation-platform-go/migrate/postgres"
	"github.com/techorionai/constellation-platform-go/outbox"
	outboxpg "github.com/techorionai/constellation-platform-go/outbox/postgres"
	"github.com/techorionai/constellation-platform-go/requestid"
	"github.com/techorionai/constellation-platform-go/retention"
	retentionpg "github.com/techorionai/constellation-platform-go/retention/postgres"
	"github.com/techorionai/constellation-platform-go/secrets"
	secretspg "github.com/techorionai/constellation-platform-go/secrets/postgres"
	"github.com/techorionai/constellation-platform-go/streams"
	streamsvk "github.com/techorionai/constellation-platform-go/streams/valkey"
	txpg "github.com/techorionai/constellation-platform-go/transaction/postgres"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/techorionai/constellation-email/api/openapi"
	charsetsadapter "github.com/techorionai/constellation-email/internal/adapters/charsets"
	"github.com/techorionai/constellation-email/internal/adapters/postgres"
	"github.com/techorionai/constellation-email/internal/adapters/valkeyqueue"
	"github.com/techorionai/constellation-email/internal/app/commands"
	inboundproc "github.com/techorionai/constellation-email/internal/app/inbound"
	"github.com/techorionai/constellation-email/internal/app/queries"
	"github.com/techorionai/constellation-email/internal/app/worker"
	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/config"
	"github.com/techorionai/constellation-email/internal/domain"
	httpapi "github.com/techorionai/constellation-email/internal/handlers/http"
	"github.com/techorionai/constellation-email/internal/ports/messages"
	"github.com/techorionai/constellation-email/internal/ports/providernotices"
	"github.com/techorionai/constellation-email/internal/ports/sendqueue"
	"github.com/techorionai/constellation-email/migrations"
)

// appName is the app key of the service. It is the stream name, the audit app,
// and the name of the service in the telemetry.
const appName = "email"

type options struct {
	// providerOpts has the test options of each provider, by the value of
	// EMAIL_PROVIDER. The file of the provider reads its own entry.
	providerOpts map[string][]any
	log          *slog.Logger
	clock        func() time.Time
	testRoutes   map[string]http.Handler
	afterSend    func(domain.MessageID) bool
}

// Option changes the composition. The options are for tests. Production code
// uses the config.
type Option func(*options)

// WithProviderOptions adds test options for the provider with this value of
// EMAIL_PROVIDER. The file of the provider defines the type of the options and
// ignores the options of other providers. Tests use it. Production code does not.
func WithProviderOptions(provider string, opts ...any) Option {
	return func(o *options) {
		if o.providerOpts == nil {
			o.providerOpts = map[string][]any{}
		}
		o.providerOpts[provider] = append(o.providerOpts[provider], opts...)
	}
}

// WithLogger sets the logger of the service.
func WithLogger(l *slog.Logger) Option { return func(o *options) { o.log = l } }

// WithClock sets the clock of the commands.
func WithClock(now func() time.Time) Option { return func(o *options) { o.clock = now } }

// WithAfterSend sets a hook that runs after each provider call and before the write
// of the result. If the hook returns true, the worker stops the message there, as
// after a crash. Tests use it. Production code does not.
func WithAfterSend(f func(domain.MessageID) bool) Option { return func(o *options) { o.afterSend = f } }

// WithTestRoute adds a route for tests. The route runs inside the cache headers
// and the panic recovery of the public server. Production code does not use it.
func WithTestRoute(pattern string, h http.Handler) Option {
	return func(o *options) {
		if o.testRoutes == nil {
			o.testRoutes = map[string]http.Handler{}
		}
		o.testRoutes[pattern] = h
	}
}

func newOptions(opts []Option) options {
	o := options{log: slog.Default()}
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// App is a running service.
type App struct {
	cfg    config.Config
	log    *slog.Logger
	db     *clientpg.Client
	kv     *clientvk.Client
	pgChk  *healthpg.Checker
	state  *health.State
	adminL net.Listener
	admin  *http.Server
	pubL   net.Listener
	pub    *http.Server
	verify *jwt.Verifier

	// stopPublishers stops the publishers of the manifest and of the event
	// types.
	stopPublishers context.CancelFunc
	publisherWG    sync.WaitGroup

	// stopBackground stops the two relays, the retention runner, and the send
	// workers.
	stopBackground context.CancelFunc
	backgroundWG   sync.WaitGroup
	backgroundCtx  context.Context

	serveWG   sync.WaitGroup
	closeOnce sync.Once
}

// PublicAddr returns the address of the public listener.
func (a *App) PublicAddr() string { return a.pubL.Addr().String() }

// AdminAddr returns the address of the admin listener.
func (a *App) AdminAddr() string { return a.adminL.Addr().String() }

type funcChecker struct {
	name string
	fn   func() error
}

func (c funcChecker) Name() string                { return c.name }
func (c funcChecker) Check(context.Context) error { return c.fn() }

// errorLevel logs an error that the caller caused at the info level.
func errorLevel(err error) slog.Level {
	if _, ok := apperrors.AsValidationError(err); ok {
		return slog.LevelInfo
	}
	if pe, ok := apperrors.AsProblem(err); ok && pe.Status < http.StatusInternalServerError {
		return slog.LevelInfo
	}
	return slog.LevelError
}

// Start runs the startup order of the service and returns when the public
// server runs. On an error it releases everything that it made. The readiness
// stays 503 until the manifest and the event types are published.
func Start(ctx context.Context, cfg config.Config, opts ...Option) (_ *App, err error) {
	o := newOptions(opts)
	log := o.log
	a := &App{cfg: cfg, log: log}
	defer func() {
		if err != nil {
			a.release(context.WithoutCancel(ctx))
		}
	}()

	// 1. The checks of the config and of the embedded files stop the start before
	// any connection.
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}
	scopes, err := httpapi.NewScopeTable(openapi.Spec)
	if err != nil {
		return nil, err
	}
	if err := httpapi.CheckAuditRoutes(scopes); err != nil {
		return nil, err
	}
	perms, err := manifest.Load(openapi.Files, openapi.EmailManifestPath)
	if err != nil {
		return nil, fmt.Errorf("own manifest: %w", err)
	}
	reg, err := eventtypes.Load(openapi.Files, openapi.EmailEventTypesPath)
	if err != nil {
		return nil, fmt.Errorf("own event types: %w", err)
	}
	if reg.App != appName {
		return nil, fmt.Errorf("own event types: the app is %q, want %q", reg.App, appName)
	}
	tokens, err := clientcred.New(cfg.Client)
	if err != nil {
		return nil, fmt.Errorf("client credentials: %w", err)
	}
	idc, err := identity.New(cfg.Identity, tokens, []string{"identity:manifest:publish"})
	if err != nil {
		return nil, fmt.Errorf("identity client: %w", err)
	}
	manifestPublisher := manifest.NewPublisher(identity.NewManifestRegistry(idc), perms, manifest.WithLogger(log))
	evc, err := events.New(cfg.Events, tokens, []string{"events:event_type:register"})
	if err != nil {
		return nil, fmt.Errorf("events client: %w", err)
	}
	typesPublisher := eventtypes.NewPublisher(events.NewEventTypeRegistry(evc), reg, eventtypes.WithLogger(log))
	// The verifiers do not call the network at make time. They are made before
	// the connections, so that a wrong config stops the start early.
	if a.verify, err = jwt.New(cfg.Auth.JWT()); err != nil {
		return nil, fmt.Errorf("make the JWT verifier: %w", err)
	}
	apiVerifier, err := introspect.New(cfg.Auth.IntrospectConfig(), tokens)
	if err != nil {
		return nil, fmt.Errorf("make the API token verifier: %w", err)
	}
	proxies, err := cfg.HTTP.TrustedProxyPrefixes()
	if err != nil {
		return nil, fmt.Errorf("%sHTTP__TRUSTED_PROXIES: %w", config.Prefix, err)
	}

	// 2. Connect to PostgreSQL and Valkey. Start the admin server. /livez is
	// 200. /readyz is 503.
	if a.db, err = clientpg.New(ctx, cfg.Database); err != nil {
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	if a.kv, err = clientvk.New(ctx, cfg.Valkey); err != nil {
		return nil, fmt.Errorf("connect to Valkey: %w", err)
	}
	if a.pgChk, err = healthpg.NewChecker(ctx, a.db.Pool); err != nil {
		return nil, fmt.Errorf("make PostgreSQL checker: %w", err)
	}
	var migrated atomic.Bool
	a.state = health.NewState(
		a.pgChk,
		healthvk.NewChecker(a.kv.Raw),
		funcChecker{"migrations", func() error {
			if !migrated.Load() {
				return errors.New("migrations are not done")
			}
			return nil
		}},
		manifestPublisher.Checker(),
		typesPublisher.Checker(),
	)
	if a.adminL, err = (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.Admin.Addr); err != nil {
		return nil, fmt.Errorf("listen on the admin address: %w", err)
	}
	a.admin = &http.Server{
		Handler:           health.NewHandler(a.state, cfg.Admin),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	a.serve(a.admin, a.adminL, "admin")

	// 3. Run the migrations with the advisory lock: the outbox set, the audit
	// outbox set, and then the own set.
	if err := RunMigrations(ctx, a.db); err != nil {
		return nil, err
	}
	migrated.Store(true)

	// 4. Make the audit writer, the stores, the queue, and the provider. Then start
	// the two relays, the retention runner, and the send workers. They read the
	// outbox tables and the message tables, thus they start after the migrations.
	auditWriter, err := audit.New(auditpg.NewInserter(), audit.Config{App: appName, ClientID: cfg.Client.ID})
	if err != nil {
		return nil, fmt.Errorf("make the audit writer: %w", err)
	}
	tx := txpg.NewTransactor(a.db.Pool)
	eventsRelay, auditRelay, err := a.newRelays()
	if err != nil {
		return nil, err
	}
	eventWriter, err := outboxpg.NewWriter(a.db.Pool, outbox.Config{App: appName, Types: reg.Types()})
	if err != nil {
		return nil, fmt.Errorf("make the event writer: %w", err)
	}
	ring, err := secrets.NewKeyRing(cfg.Secrets)
	if err != nil {
		return nil, fmt.Errorf("secrets: %w", err)
	}
	o.log = log
	prov, err := providers[cfg.Provider].build(ctx, cfg, secrets.NewService(ring, secretspg.NewRepository(a.db.Pool)), o)
	if err != nil {
		return nil, fmt.Errorf("make the provider %q: %w", cfg.Provider, err)
	}
	sender := prov.sender
	// Only the selected provider has a decoder, and only if it has notifications.
	decoders := providernotices.Static{}
	if prov.decoder != nil {
		decoders[cfg.Provider] = prov.decoder
	}
	if err := CheckProviderLimits(sender.Capabilities()); err != nil {
		return nil, err
	}
	messageStore, err := postgres.NewMessages(postgres.MessagesDeps{
		Pool: a.db.Pool, Tx: tx, Events: eventWriter, Audit: auditWriter, Actor: outbox.ServiceActor(cfg.Client.ID),
		NotifyEvents: eventsRelay.Notify, NotifyAudit: auditRelay.Notify,
	})
	if err != nil {
		return nil, err
	}
	idempotencyStore := postgres.NewIdempotency(a.db.Pool)
	queue, err := valkeyqueue.New(a.kv.Raw, a.kv.Keys.Key("sendq"))
	if err != nil {
		return nil, err
	}
	templateRepo := postgres.NewTemplates(a.db.Pool)
	ruleRepo := postgres.NewSenderRules(a.db.Pool)
	suppressionRepo := postgres.NewSuppressions(a.db.Pool)
	deliveryStore := postgres.NewDeliveries(a.db.Pool)
	inboundStore := postgres.NewInbound(a.db.Pool)
	var inboundProcessor *inboundproc.Processor
	if cfg.Inbound.Enabled {
		inboundProcessor, err = inboundproc.New(inboundproc.Deps{
			Store: inboundStore, Content: prov.content, Charsets: charsetsadapter.New(), Tx: tx, Events: eventWriter,
			NotifyEvents: eventsRelay.Notify, ClientID: cfg.Client.ID, Policy: retryPolicy(cfg.Worker),
			Concurrency: cfg.Inbound.Concurrency, PollInterval: cfg.Inbound.PollInterval, MaxAttempts: cfg.Inbound.MaxAttempts,
			MaxAge: cfg.Inbound.MaxAge, ProcessTimeout: cfg.Inbound.ProcessTimeout, MaxBytes: cfg.Inbound.MaxMessageBytes,
			Log: log, Now: o.clock,
		})
		if err != nil {
			return nil, err
		}
	}
	sendWorker, err := worker.New(worker.Deps{
		Messages: messageStore, Suppressions: suppressionRepo, Rules: ruleRepo, Queue: queue, Sender: sender, Tx: tx,
		Provider: cfg.Provider, Policy: retryPolicy(cfg.Worker),
		Concurrency: cfg.Worker.Concurrency, PollInterval: cfg.Worker.PollInterval, Lease: cfg.Worker.Lease,
		ReconcileInterval: cfg.Worker.ReconcileInterval, Log: log, Now: o.clock, AfterSend: o.afterSend,
	})
	if err != nil {
		return nil, err
	}
	extraJobs, err := a.messageJobs(messageStore, queue)
	if err != nil {
		return nil, err
	}
	if err := a.startBackground(ctx, eventsRelay, auditRelay, extraJobs, apiVerifier); err != nil {
		return nil, err
	}
	a.backgroundWG.Add(1)
	go func() {
		defer a.backgroundWG.Done()
		sendWorker.Run(a.backgroundCtx)
	}()
	if inboundProcessor != nil {
		a.backgroundWG.Add(1)
		go func() {
			defer a.backgroundWG.Done()
			inboundProcessor.Run(a.backgroundCtx)
		}()
	}

	// 5. Publish the manifest and the event types in the background. A producer
	// gets a token for the audience events only after the registration.
	pubCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	a.stopPublishers = stop
	a.publisherWG.Add(2)
	go func() {
		defer a.publisherWG.Done()
		if err := manifestPublisher.Run(pubCtx); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("the own manifest is not published", "error", err)
		}
	}()
	go func() {
		defer a.publisherWG.Done()
		if err := typesPublisher.Run(pubCtx); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("the own event types are not registered", "error", err)
		}
	}()

	// 6. Make the audit writer, the commands, and the queries, and start the public
	// server.
	refusals, err := commands.NewRefusals(commands.RefusalsDeps{
		Tx: tx, Writer: auditWriter, Limiter: commands.NewRefusedLimiter(cfg.Audit.RefusedLimitPerMinute, nil),
		NotifyAudit: auditRelay.Notify, Log: log, Now: o.clock,
	})
	if err != nil {
		return nil, err
	}
	base := commands.Base{
		Tx: tx, Audit: auditWriter, Refusals: refusals, NotifyAudit: auditRelay.Notify, Log: log, Now: o.clock,
	}
	gate := commands.NewNotificationGate(o.clock)
	notifyBase := base
	notifyBase.ClientID = cfg.Client.ID
	recordNotification, err := commands.NewRecordProviderNotification(commands.RecordProviderNotificationDeps{
		Base: notifyBase, Decoders: decoders, Store: deliveryStore, Gate: gate, Events: eventWriter, NotifyEvents: eventsRelay.Notify,
		Inbound: inboundStore, InboundEnabled: cfg.Inbound.Enabled, NotifyInbound: wakeInbound(inboundProcessor),
	})
	if err != nil {
		return nil, err
	}
	templateDeps := commands.TemplateDeps{Base: base, Repo: templateRepo}
	ruleDeps := commands.SenderRuleDeps{Base: base, Repo: ruleRepo}
	suppressionDeps := commands.SuppressionDeps{Base: base, Repo: suppressionRepo}
	createTemplate, err := commands.NewCreateTemplate(templateDeps)
	if err != nil {
		return nil, err
	}
	updateTemplate, err := commands.NewUpdateTemplate(templateDeps)
	if err != nil {
		return nil, err
	}
	deleteTemplate, err := commands.NewDeleteTemplate(templateDeps)
	if err != nil {
		return nil, err
	}
	createRule, err := commands.NewCreateSenderRule(ruleDeps)
	if err != nil {
		return nil, err
	}
	deleteRule, err := commands.NewDeleteSenderRule(ruleDeps)
	if err != nil {
		return nil, err
	}
	createSuppression, err := commands.NewCreateSuppression(suppressionDeps)
	if err != nil {
		return nil, err
	}
	deleteSuppression, err := commands.NewDeleteSuppression(suppressionDeps)
	if err != nil {
		return nil, err
	}
	sendMessage, err := commands.NewSendMessage(commands.SendMessageDeps{
		Base: base, Messages: messageStore, Idempotency: idempotencyStore, Templates: templateRepo, Rules: ruleRepo,
		Suppressions: suppressionRepo, Queue: queue, Events: eventWriter, NotifyEvents: eventsRelay.Notify,
		MaxMessageBytes: sender.Capabilities().MaxMessageBytes,
	})
	if err != nil {
		return nil, err
	}
	inboundReader := queries.InboundReader{Store: inboundStore, Tx: tx, Audit: auditWriter, NotifyAudit: auditRelay.Notify}
	listInbound, err := queries.NewListInboundMessages(inboundReader)
	if err != nil {
		return nil, err
	}
	getInbound, err := queries.NewGetInboundMessage(inboundReader)
	if err != nil {
		return nil, err
	}
	getInboundRaw, err := queries.NewGetInboundRaw(inboundReader, cfg.Inbound.AttachmentConcurrency)
	if err != nil {
		return nil, err
	}
	getInboundAttachment, err := queries.NewGetInboundAttachment(inboundReader, domain.DefaultInboundLimits(), cfg.Inbound.AttachmentConcurrency, charsetsadapter.New().Reader)
	if err != nil {
		return nil, err
	}
	a.verify.Start(context.WithoutCancel(ctx))
	observe := []decorators.Option{decorators.WithLogger(log), decorators.WithErrorLevel(errorLevel)}
	verifier := auth.ByFormat(a.verify, apiVerifier)
	api := httpapi.New(httpapi.Deps{
		CreateTemplate: decorators.ApplyTracing(decorators.ApplyLogging(createTemplate, "CreateTemplate", observe...), "CreateTemplate"),
		UpdateTemplate: decorators.ApplyTracing(decorators.ApplyLogging(updateTemplate, "UpdateTemplate", observe...), "UpdateTemplate"),
		DeleteTemplate: decorators.ApplyTracingNoResult(decorators.ApplyLoggingNoResult[commands.DeleteTemplate](deleteTemplate, "DeleteTemplate", observe...), "DeleteTemplate"),
		GetTemplate:    decorators.ApplyTracing(decorators.ApplyLogging(queries.NewGetTemplate(templateRepo), "GetTemplate", observe...), "GetTemplate"),
		ListTemplates:  decorators.ApplyTracing(decorators.ApplyLogging(queries.NewListTemplates(templateRepo), "ListTemplates", observe...), "ListTemplates"),

		CreateSenderRule: decorators.ApplyTracing(decorators.ApplyLogging(createRule, "CreateSenderRule", observe...), "CreateSenderRule"),
		DeleteSenderRule: decorators.ApplyTracingNoResult(decorators.ApplyLoggingNoResult[commands.DeleteSenderRule](deleteRule, "DeleteSenderRule", observe...), "DeleteSenderRule"),
		ListSenderRules:  decorators.ApplyTracing(decorators.ApplyLogging(queries.NewListSenderRules(ruleRepo), "ListSenderRules", observe...), "ListSenderRules"),

		CreateSuppression: decorators.ApplyTracing(decorators.ApplyLogging(createSuppression, "CreateSuppression", observe...), "CreateSuppression"),
		DeleteSuppression: decorators.ApplyTracingNoResult(decorators.ApplyLoggingNoResult[commands.DeleteSuppression](deleteSuppression, "DeleteSuppression", observe...), "DeleteSuppression"),
		ListSuppressions:  decorators.ApplyTracing(decorators.ApplyLogging(queries.NewListSuppressions(suppressionRepo), "ListSuppressions", observe...), "ListSuppressions"),
		LookupSuppression: decorators.ApplyTracing(decorators.ApplyLogging(queries.NewLookupSuppression(suppressionRepo), "LookupSuppression", observe...), "LookupSuppression"),

		RecordProviderNotification: decorators.ApplyTracingNoResult(decorators.ApplyLoggingNoResult[commands.RecordProviderNotification](recordNotification, "RecordProviderNotification", observe...), "RecordProviderNotification"),
		NotificationGate:           gate,

		SendMessage:  decorators.ApplyTracing(decorators.ApplyLogging(sendMessage, "SendMessage", observe...), "SendMessage"),
		GetMessage:   decorators.ApplyTracing(decorators.ApplyLogging(queries.NewGetMessage(messageStore), "GetMessage", observe...), "GetMessage"),
		ListMessages: decorators.ApplyTracing(decorators.ApplyLogging(queries.NewListMessages(messageStore), "ListMessages", observe...), "ListMessages"),

		ListInboundMessages:  decorators.ApplyTracing(decorators.ApplyLogging(listInbound, "ListInboundMessages", observe...), "ListInboundMessages"),
		GetInboundMessage:    decorators.ApplyTracing(decorators.ApplyLogging(getInbound, "GetInboundMessage", observe...), "GetInboundMessage"),
		GetInboundRaw:        decorators.ApplyTracing(decorators.ApplyLogging(getInboundRaw, "GetInboundRaw", observe...), "GetInboundRaw"),
		GetInboundAttachment: decorators.ApplyTracing(decorators.ApplyLogging(getInboundAttachment, "GetInboundAttachment", observe...), "GetInboundAttachment"),

		Verifier:   verifier,
		Scopes:     scopes,
		Log:        log,
		TestRoutes: o.testRoutes,
		AuditDenied: func(ctx context.Context, p auth.Principal, action, targetType, targetID string) {
			refusals.Write(ctx, p, commands.Refused{
				Action: action, Result: audit.Denied, TargetType: targetType, TargetID: targetID,
				Code: commands.CodeForbidden, Summary: "Request denied",
			})
		},
		AuditInvalid: func(ctx context.Context, p auth.Principal, action, targetType, targetID, code string) {
			refusals.Write(ctx, p, commands.Refused{
				Action: action, Result: audit.Invalid, TargetType: targetType, TargetID: targetID,
				Code: code, Summary: "Request not valid",
			})
		},
	})
	handler := otelhttp.NewHandler(
		requestid.Middleware()(clientinfo.Middleware(clientinfo.Config{TrustedProxies: proxies})(api.Handler())), appName)
	if a.pubL, err = (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.HTTP.Addr); err != nil {
		return nil, fmt.Errorf("listen on the public address: %w", err)
	}
	a.pub = &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	a.serve(a.pub, a.pubL, "public")
	a.state.MarkStarted()
	return a, nil
}

func (a *App) serve(srv *http.Server, l net.Listener, name string) {
	a.serveWG.Add(1)
	go func() {
		defer a.serveWG.Done()
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.log.Error("server stopped", "server", name, "error", err)
		}
	}()
}

// Shutdown stops the service in the order of the platform-go guide: drain the
// admin server, stop the public server, stop the publishers, the relays, and
// the retention runner, close the clients, and stop the admin server last.
func (a *App) Shutdown(ctx context.Context) error {
	var errs []error
	if a.state != nil {
		a.state.MarkDraining()
		t := time.NewTimer(a.cfg.Admin.DrainDelay)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
		}
	}
	if a.pub != nil {
		errs = append(errs, a.pub.Shutdown(ctx))
	}
	a.release(ctx)
	return errors.Join(errs...)
}

// release stops everything that Start made. It is safe to call it more than
// one time.
func (a *App) release(ctx context.Context) {
	a.closeOnce.Do(func() {
		if a.pub != nil {
			_ = a.pub.Close()
		}
		if a.stopPublishers != nil {
			a.stopPublishers()
			a.publisherWG.Wait()
		}
		if a.stopBackground != nil {
			a.stopBackground()
			a.backgroundWG.Wait()
		}
		if a.verify != nil {
			a.verify.Close()
		}
		if a.pgChk != nil {
			a.pgChk.Close()
		}
		if a.kv != nil {
			a.kv.Close()
		}
		if a.db != nil {
			a.db.Close()
		}
		if a.admin != nil {
			sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = a.admin.Shutdown(sctx)
			cancel()
		}
		if a.adminL != nil {
			_ = a.adminL.Close()
		}
		if a.pubL != nil {
			_ = a.pubL.Close()
		}
		a.serveWG.Wait()
	})
}

// RunMigrations runs the migrations of the service with the advisory lock. The
// order is the outbox set, the audit outbox set, the secrets set, and then the
// own set.
func RunMigrations(ctx context.Context, db *clientpg.Client) error {
	outboxMigrator, err := migratepg.NewMigrator(db.Pool, outboxpg.Migrations(),
		migratepg.MigratorOptions{MigrationsTable: outboxpg.MigrationsTable})
	if err != nil {
		return fmt.Errorf("make the outbox migrator: %w", err)
	}
	if _, err := migrate.Run(ctx, migratepg.NewLocker(db.Pool, outboxpg.MigrationsTable), outboxMigrator,
		migrate.Options{Name: outboxpg.MigrationsTable}); err != nil {
		return fmt.Errorf("run the outbox migrations: %w", err)
	}
	auditMigrator, err := migratepg.NewMigrator(db.Pool, auditpg.Migrations(),
		migratepg.MigratorOptions{MigrationsTable: auditpg.MigrationsTable})
	if err != nil {
		return fmt.Errorf("make the audit outbox migrator: %w", err)
	}
	if _, err := migrate.Run(ctx, migratepg.NewLocker(db.Pool, auditpg.MigrationsTable), auditMigrator,
		migrate.Options{Name: auditpg.MigrationsTable}); err != nil {
		return fmt.Errorf("run the audit outbox migrations: %w", err)
	}
	secretsMigrator, err := migratepg.NewMigrator(db.Pool, secretspg.Migrations(),
		migratepg.MigratorOptions{MigrationsTable: secretspg.MigrationsTable})
	if err != nil {
		return fmt.Errorf("make the secrets migrator: %w", err)
	}
	if _, err := migrate.Run(ctx, migratepg.NewLocker(db.Pool, secretspg.MigrationsTable), secretsMigrator,
		migrate.Options{Name: secretspg.MigrationsTable}); err != nil {
		return fmt.Errorf("run the secrets migrations: %w", err)
	}
	migrator, err := migratepg.NewMigrator(db.Pool, migrations.Files, migratepg.MigratorOptions{})
	if err != nil {
		return fmt.Errorf("make the migrator: %w", err)
	}
	if _, err := migrate.Run(ctx, migratepg.NewLocker(db.Pool, ""), migrator, migrate.Options{}); err != nil {
		return fmt.Errorf("run the migrations: %w", err)
	}
	return nil
}

// newRelays makes the event relay and the audit relay. A commit tells them about
// a new row with Notify.
func (a *App) newRelays() (eventsRelay, auditRelay *outbox.Relay, err error) {
	eventsRelay, err = outbox.NewRelay(outboxpg.NewStore(a.db.Pool), streamsvk.NewPublisher(a.kv.Raw, appName),
		outbox.RelayOptions{Name: "events", Logger: a.log})
	if err != nil {
		return nil, nil, fmt.Errorf("make the event relay: %w", err)
	}
	auditStore, err := outboxpg.NewStoreFor(a.db.Pool, auditpg.Table)
	if err != nil {
		return nil, nil, fmt.Errorf("make the audit outbox store: %w", err)
	}
	auditRelay, err = outbox.NewRelay(auditStore, streamsvk.NewPublisher(a.kv.Raw, appName, streamsvk.WithFamily(streams.Audit)),
		outbox.RelayOptions{Name: "audit", Logger: a.log})
	if err != nil {
		return nil, nil, fmt.Errorf("make the audit relay: %w", err)
	}
	return eventsRelay, auditRelay, nil
}

// messageJobs makes the retention jobs of the messages and of the idempotency
// keys (decision D21).
func (a *App) messageJobs(store messages.Store, queue sendqueue.Queue) ([]retention.Job, error) {
	keyPurger, err := retentionpg.NewTablePurger(a.db.Pool, retentionpg.TableSpec{Table: "idempotency_keys", TimeColumn: "created_at", KeyColumn: "message_id"})
	if err != nil {
		return nil, fmt.Errorf("make the idempotency key purger: %w", err)
	}
	notificationPurger, err := retentionpg.NewTablePurger(a.db.Pool, retentionpg.TableSpec{
		Table: "provider_notifications", TimeColumn: "received_at", KeyColumn: "notification_id",
	})
	if err != nil {
		return nil, fmt.Errorf("make the provider notification purger: %w", err)
	}
	inboundPurger, err := retentionpg.NewTablePurger(a.db.Pool, retentionpg.TableSpec{
		Table: "inbound_messages", TimeColumn: "received_at", KeyColumn: "id",
	})
	if err != nil {
		return nil, fmt.Errorf("make the inbound message purger: %w", err)
	}
	r := a.cfg.Retention
	return []retention.Job{
		{
			Name: "inbound_messages", Config: r.InboundMessages, DefaultPeriod: config.DefaultInboundMessageRetentionPeriod,
			Purger: inboundPurger,
		},
		{
			Name: "provider_notifications", Config: r.ProviderNotifications, DefaultPeriod: config.DefaultProviderNotificationRetentionPeriod,
			Purger: notificationPurger,
		},
		{Name: "messages", Config: r.Messages, DefaultPeriod: config.DefaultMessageRetentionPeriod, Purger: worker.Purger{Store: store, Queue: queue}},
		{Name: "idempotency_keys", Config: r.IdempotencyKeys, DefaultPeriod: config.DefaultMessageRetentionPeriod, Purger: keyPurger},
	}, nil
}

// wakeInbound returns the function that wakes the processor after a commit. It
// does nothing if inbound email is off.
func wakeInbound(p *inboundproc.Processor) func() {
	if p == nil {
		return nil
	}
	return p.Wake
}

// retryPolicy maps the config of the worker to the retry rules of the domain.
func retryPolicy(w config.Worker) domain.RetryPolicy {
	return domain.RetryPolicy{Base: w.Retry.Base, Max: w.Retry.Max, Attempts: w.Retry.Attempts, MaxAge: w.MaxAge}
}

// startBackground starts the event relay, the audit relay, and the retention
// runner in goroutines, and the revocation listener of API tokens. The runner
// also has the extra jobs.
func (a *App) startBackground(ctx context.Context, eventsRelay, auditRelay *outbox.Relay, extra []retention.Job, apiVerifier *introspect.Verifier) error {
	outboxPurger, err := retentionpg.NewTablePurger(a.db.Pool, retentionpg.TableSpec{Table: outboxpg.Table, TimeColumn: "published_at"})
	if err != nil {
		return fmt.Errorf("make the outbox purger: %w", err)
	}
	auditPurger, err := retentionpg.NewTablePurger(a.db.Pool, retentionpg.TableSpec{Table: auditpg.Table, TimeColumn: "published_at"})
	if err != nil {
		return fmt.Errorf("make the audit outbox purger: %w", err)
	}
	locker, err := retentionpg.NewLocker(a.db.Pool)
	if err != nil {
		return fmt.Errorf("make the retention locker: %w", err)
	}
	r := a.cfg.Retention
	jobs := []retention.Job{
		{Name: "outbox", Config: r.Outbox, DefaultPeriod: config.DefaultEventRetentionPeriod, Purger: outboxPurger},
		{
			Name: "event_stream", Config: r.EventStream, DefaultPeriod: config.DefaultEventRetentionPeriod,
			Purger: streamsvk.NewTrimPurger(a.kv.Raw, appName),
		},
		{Name: "audit_outbox", Config: r.AuditOutbox, DefaultPeriod: config.DefaultAuditRetentionPeriod, Purger: auditPurger},
		{
			Name: "audit_stream", Config: r.AuditStream, DefaultPeriod: config.DefaultAuditRetentionPeriod,
			Purger: streamsvk.NewTrimPurger(a.kv.Raw, appName, streamsvk.WithFamily(streams.Audit)),
		},
	}
	runner, err := retention.NewRunner(locker, append(jobs, extra...), retention.RunnerOptions{})
	if err != nil {
		return fmt.Errorf("make the retention runner: %w", err)
	}
	// The listener has its own logger options. It logs a warning and tries again
	// when it cannot read the stream. It never logs a token value or a token ID.
	listener, err := introspect.NewRevocationListener(apiVerifier, a.kv.Raw, a.cfg.Auth.Introspect.Revocation,
		introspect.WithRevocationLogger(a.log))
	if err != nil {
		return fmt.Errorf("make the revocation listener: %w", err)
	}
	bgCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	a.stopBackground, a.backgroundCtx = stop, bgCtx
	a.backgroundWG.Add(4)
	go func() {
		defer a.backgroundWG.Done()
		_ = listener.Run(bgCtx)
	}()
	go func() {
		defer a.backgroundWG.Done()
		_ = eventsRelay.Run(bgCtx)
	}()
	go func() {
		defer a.backgroundWG.Done()
		_ = auditRelay.Run(bgCtx)
	}()
	go func() {
		defer a.backgroundWG.Done()
		_ = runner.Run(bgCtx)
	}()
	return nil
}
