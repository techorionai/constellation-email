# Architecture

The email service follows the hexagonal layout of the platform. This version has the admin resources: templates, sender rules, and suppressions. The provider ports, the SMTP adapter, the SES adapter, and the send queue come in the next issues.

## Layout

| Package | Content | Permitted imports |
| ------- | ------- | ----------------- |
| `internal/domain` | Template, sender rule, suppression, address checks, template parse and render | Allow list: standard library, except `net/smtp` |
| `internal/ports/<name>` | The store ports. The provider ports come in the next issue | Allow list: standard library except `net/smtp`, `internal/domain`, `internal/common` |
| `internal/app` | Commands and queries | Allow list: the ports list, `internal/ports`, `internal/app`, `constellation-platform-go`, `go.opentelemetry.io/otel`, `github.com/google/uuid` |
| `internal/adapters/postgres` | The stores | `internal/ports`, `internal/domain`, pgx |
| `internal/adapters/<provider>` | Provider adapters (next issues) | `internal/ports`, `internal/domain`, the provider SDK |
| `internal/handlers/http` | The REST server | `internal/app`, `internal/domain` |
| `internal/services` | The composition root | All |
| `internal/archtest` | The lists and the test of the provider independence rule | Standard library |

## Provider independence

The email domain does not depend on a mail provider. The provider is an adapter behind the ports, and a config option selects it (the option comes with the first adapter in the next issue). Today the providers are SMTP and AWS SES. A later provider gets a new adapter and a new config value. It needs no change in the domain, the ports, or the application layer.

The rule:

- `internal/domain`, `internal/ports`, `internal/app`, and `internal/handlers` do not import a provider SDK or a mail protocol library.
- The domain, the ports, and the application layer have an allow list. The allow list of the domain is the standard library except `net/smtp`. The allow list of the ports adds the own `internal/domain` and `internal/common` packages. The allow list of the application layer adds the own `internal/ports` and `internal/app` packages, `github.com/techorionai/constellation-platform-go`, `go.opentelemetry.io/otel`, and `github.com/google/uuid`.
- The handlers have a deny list, because their dependency tree is large.
- All 4 layers deny each prefix of the forbidden list in `internal/archtest/forbidden.go`: `github.com/aws/`, `net/smtp`, `github.com/wneessen/go-mail`, `github.com/emersion/`, and `github.com/jordan-wright/email`.
- Only `internal/adapters/<provider>/` and `internal/services/` can import a provider SDK.

An allow list refuses a new SDK that is not in the forbidden list, for example `github.com/sendgrid/`, in the domain, the ports, and the application layer.

Two checks enforce the rule:

1. The depguard rules in `.golangci.yml`. The rules `domain`, `ports`, and `app` use `list-mode: strict` with the allow list. Each of the 4 rules has a deny entry for each forbidden prefix. depguard checks direct imports only. The test of `resources/test/lint` (U2) shows that the rules refuse an import of `net/smtp` in the domain, an import of the AWS SES SDK in a port, an import of a module that is not on the allow list, an import of a mail library in the application layer, and an import of an adapter in a handler.
2. The Go test in `internal/archtest`. It runs `go list -deps -json` and compares each dependency, also an indirect dependency, with the rule. A port that imports a helper package that imports the AWS SDK fails this test. The failure message names the package, the dependency, and the import chain.

The test `lists_test.go` compares the lists of `internal/archtest` with `.golangci.yml`, so the two checks use the same lists.

### Result for `net/smtp` in the domain

In `list-mode: strict`, the allow entry `$gostd` and the deny entry `net/smtp` match the same import path. The test U2 of `resources/test/lint` shows that the deny entry wins: depguard refuses `net/smtp` in the domain. The `go list -deps` test is a second check for it.

### Add a provider

1. Add the adapter in `internal/adapters/<provider>/`. It implements the provider ports.
2. Add a config value for the provider.
3. Add the prefix of the provider SDK to `internal/archtest/forbidden.go`, and to the deny list of each of the 4 layer rules in `.golangci.yml`.
4. The adapter must pass the contract test suite of the provider ports (from the next issue).

### Add a module to the allow list

A person adds a module to `internal/archtest/allowed.go` and to the rule `app` of `.golangci.yml` only if the module is not a provider SDK and not a mail library. The reviewer of the change checks this. Only the app layer has the list `Transitive`. It has the exact modules that `go list -deps ./internal/app/...` shows. The domain and the ports have no module and no `Transitive` list, so a `golang.org/x` import there fails the `go list` test and depguard.

## Startup order

1. Config and telemetry. The scope table from the embedded spec. The manifest file and the event type file.
2. PostgreSQL and Valkey. The admin server. `/livez` is 200. `/readyz` is 503.
3. The migrations with an advisory lock: the outbox set, the audit outbox set, then the own set.
4. The event relay, the audit relay, and the retention runner.
5. The publishers of the manifest and of the event types. `/readyz` is 200 after both are done.
6. The public server.

## Transactions

A change of an admin resource writes the resource row and the audit entry in one transaction. A refused change writes an audit entry with the result `denied` or `invalid` in a short transaction of its own, because the transaction of the refused change rolled back. A limit for each principal (`EMAIL_AUDIT__REFUSED_LIMIT_PER_MINUTE`) stops a caller that fills the audit trail. A read writes no audit entry.

## Telemetry

The service uses OpenTelemetry for the logs, the traces, and the metrics. A log record, a span, and a problem body have no address and no token. The HTTP handler adds the request ID and the trace ID to each problem body.
