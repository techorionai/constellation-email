# Architecture

The email service follows the hexagonal layout of the platform. This version has the admin resources (templates, sender rules, and suppressions) and the outbound send path: the provider port, the SMTP adapter, the send queue, and the send worker. The SES adapter comes in a later issue.

## Layout

| Package | Content | Permitted imports |
| ------- | ------- | ----------------- |
| `internal/domain` | Template, sender rule, suppression, message, the send result and failure types, the MIME builder, the state rules, address checks, template parse and render | Allow list: standard library, except `net/smtp` |
| `internal/ports/<name>` | The store ports (`messages`, `idempotency`, `templates`, ...), the queue port (`sendqueue`), and the provider port (`mailsender`) with its contract test suite (`mailsender/sendertest`) | Allow list: standard library except `net/smtp`, `internal/domain`, `internal/common` |
| `internal/app` | Commands, queries, and the send worker (`internal/app/worker`) | Allow list: the ports list, `internal/ports`, `internal/app`, `constellation-platform-go`, `go.opentelemetry.io/otel`, `github.com/google/uuid` |
| `internal/adapters/postgres` | The stores | `internal/ports`, `internal/domain`, pgx, `constellation-platform-go` |
| `internal/adapters/valkeyqueue` | The send queue | `internal/ports`, `internal/domain`, valkey-go |
| `internal/adapters/smtp` | The SMTP provider (and its test server `smtptest`) | `internal/ports`, `internal/domain`, `net/smtp` |
| `internal/adapters/memorysender`, `internal/adapters/memory` | In-memory adapters for unit tests. They are no provider for production | `internal/ports`, `internal/domain` |
| `internal/handlers/http` | The REST server | `internal/app`, `internal/domain` |
| `internal/services` | The composition root | All |
| `internal/archtest` | The lists and the test of the provider independence rule | Standard library |

## Provider independence

The email domain does not depend on a mail provider. The provider is an adapter behind the ports, and the option `EMAIL_PROVIDER` selects it. Today the providers are SMTP (`smtp`) and AWS SES (`ses`). A later provider gets a new adapter and a new config value. It needs no change in the domain, the ports, or the application layer.

The rule:

- `internal/domain`, `internal/ports`, `internal/app`, and `internal/handlers` do not import a provider SDK or a mail protocol library.
- The domain, the ports, the application layer, and the handlers have an allow list. The allow list of the domain is the standard library except `net/smtp`. The allow list of the ports adds the own `internal/domain` and `internal/common` packages. The allow list of the application layer adds the own `internal/ports` and `internal/app` packages, `github.com/techorionai/constellation-platform-go`, `go.opentelemetry.io/otel`, and `github.com/google/uuid`. The allow list of the handlers is the list of the application layer, the own `internal/handlers` package, `github.com/oapi-codegen/runtime`, and `gopkg.in/yaml.v3`. The own `internal/adapters` and `internal/services` packages are not on it.
- All 4 layers also deny each prefix of the forbidden list in `internal/archtest/forbidden.go`: `github.com/aws/`, `net/smtp`, `github.com/wneessen/go-mail`, `github.com/emersion/`, and `github.com/jordan-wright/email`.
- Only `internal/adapters/<provider>/` and `internal/services/` can import a provider SDK.

An allow list refuses a new SDK that is not in the forbidden list, for example `github.com/sendgrid/`, in the domain, the ports, the application layer, and the handlers.

Two checks enforce the rule:

1. The depguard rules in `.golangci.yml`. The rules `domain`, `ports`, `app`, and `handlers` use `list-mode: strict` with the allow list. Each of the 4 rules has a deny entry for each forbidden prefix. depguard checks direct imports only. The test of `resources/test/lint` (U2) shows that the rules refuse an import of `net/smtp` in the domain, an import of the AWS SES SDK in a port, an import of a module that is not on the allow list, an import of a mail library in the application layer, and an import of an adapter in a handler.
2. The Go test in `internal/archtest`. It runs `go list -deps -json` and compares each dependency, also an indirect dependency, with the rule. A port that imports a helper package that imports the AWS SDK fails this test. The failure message names the package, the dependency, and the import chain.

The test `lists_test.go` compares the lists of `internal/archtest` with `.golangci.yml`, so the two checks use the same lists.

### Result for `net/smtp` in the domain

In `list-mode: strict`, the allow entry `$gostd` and the deny entry `net/smtp` match the same import path. The test U2 of `resources/test/lint` shows that the deny entry wins: depguard refuses `net/smtp` in the domain. The `go list -deps` test is a second check for it.

### The provider port and the domain send types

The domain and the application layer know only the port `mailsender.Sender`. It has two methods: `Send` and `Capabilities`. `Send` takes an `OutboundMessage` (the message ID, the envelope sender, the envelope recipients, and the RFC 5322 bytes) and returns a `domain.SendResult` or a `*domain.SendError`. These types are in `internal/domain/send.go`. An adapter maps each error and reply of its provider to them, so the state rules of the domain (`internal/domain/message.go`) read only domain values. The message is the same RFC 5322 bytes for each provider, because `domain.BuildMessage` makes them. See [Providers](providers.md).

The store ports take domain values only. `messages.Store.WriteResult` writes a `domain.SendOutcome`: the new message and recipients, the new suppressions, the events (`domain.MessageEvent`), and the audit entries (`domain.AuditNote`). The PostgreSQL adapter maps them to the outbox writer and the audit writer of `platform-go` in one transaction. The allow lists of the domain, the ports, and the application layer do not change for this code.

### The contract test suite

`sendertest.Run(t, Harness)` runs 13 cases against a provider or an emulator. Each adapter calls it in its tests. The in-memory adapter, the SMTP adapter, and the SES adapter pass it.

### The port of the delivery notifications

A provider that reports the delivery of a message sends a notification to the service. The port `internal/ports/providernotices` is provider-neutral:

- `Decoder.Decode(ctx, Raw) (Notification, error)`. `Raw` has all request headers, the body, and the receive time. `Notification` has a list of `domain.DeliveryEvent`. The decoder checks that the request is authentic and decodes it. Only the adapter selects and reads the provider headers.
- `ErrRefused` means that the request is not authentic. `ErrMalformed` means that the request is authentic but the service cannot read it. Each error has a fixed reason code for the logs and no provider text.
- `PayloadDecoder.DecodePayload` decodes the payload that an authentic envelope carries. This lets one adapter check a signed transport and another adapter decode the content. An adapter cannot import another adapter, so the composition root joins them.
- `Registry` finds the decoder of a provider key. A provider with no notifications has no decoder.

`domain.DeliveryEvent` has the provider reference, the kind (`delivered`, `bounced`, or `complained`), the bounce type, the recipient addresses, the time, and a notification ID. The adapter takes the notification ID from the authenticated part of the message, so a repeated notification is a replay check only if the ID is authentic. The event has no subject, no header, and no diagnostic text of the provider.

`noticestest.Run(t, Harness)` is the contract test suite of the port. It runs the cases N1 to N10: the 3 kinds, a message with a changed byte, a body that is not JSON, a kind that the service does not use, the same notification 2 times, the types of the event, and a changed ID outside the authenticated part. Each decoder calls it.

The adapters for SES are `internal/adapters/sns` (the envelope, the signature, and the subscription confirmation) and `internal/adapters/sesnotify` (the SES JSON in the 2 forms). `sns` imports the standard library and the port only. `sesnotify` imports the standard library, the domain, and the port only. The map entry `ses` in `internal/services/providers.go` points to `internal/services/providers_ses.go`. That file makes the sender and the joined decoder, and it is the only file of the composition root that imports these adapters. The service registers a decoder only for the selected provider.

The command `RecordProviderNotification` in the application layer calls the decoder of the provider key. In one transaction it records the notification ID, finds the message by the provider reference, and applies each event with the state rules of the domain: `delivered` does not replace `bounced` or `complained`, and `bounced` does not replace `complained`. It writes one event for each notification that changes a recipient, the suppression of a permanent bounce or of a complaint, and the audit entries. The handler, the command, and the domain have no provider name, no provider header name, and no provider check.

### Inbound email

A provider that receives mail for the service sends a notice. The notice has the message, or it has a reference to the message that the provider stored. Inbound email uses 4 provider-neutral ports. The domain owns the inbound types. No SES, SNS, S3, or AWS type or import is in the domain, the ports, the application layer, or the handlers.

| Part | Package | What it does |
| ---- | ------- | ------------ |
| Domain types | `internal/domain/inbound.go` | `InboundReceipt` (the decoder result), `InboundContent` (`Raw` or `Ref`), `ContentRef`, `Verdicts`, `InboundMessage` (the parsed message) |
| Parser | `internal/domain/inbound_parse.go` | `ParseInbound`, `InboundAttachment`, `SafeAttachmentName`. It uses the standard library only. The limits stop a MIME bomb: a header block of 256 KiB, a depth of 10, 200 parts, and 100 addresses |
| Notice port | `internal/ports/providernotices` | `Notification.Inbound` has the receipts. The same decoder, the same checks, and the same endpoint as the delivery notices |
| Content port | `internal/ports/inboundcontent` | `Fetcher.Fetch(ctx, ref, maxBytes)` reads a message that the provider stored |
| Store port | `internal/ports/inbound` | The store of the command, of the processor, and of the read queries |
| Charset port | `internal/ports/charsets` | `Decoder.Reader` decodes a character set to UTF-8. The domain parser takes the method as its charset function |

The adapters for SES are `internal/adapters/sesnotify` (the `Received` notice), `internal/adapters/s3content` (the `Fetcher` with S3), and `internal/adapters/charsets` (the charset tables of `golang.org/x/text`). The store adapters are `internal/adapters/postgres` and `internal/adapters/memory`. `s3content` is the only package that imports the S3 SDK. `internal/services/providers_ses.go` builds the fetcher and gives it to the processor as `built.content`. A provider with no stored form has no fetcher, and a row with a reference then fails with `content_refused`.

The flow:

1. The provider sends a notice. The route and the SNS adapter do the checks of the delivery notices. The decoder gives an `InboundReceipt`. It checks that the store location of a stored message is the configured location (the source rule).
2. The command `RecordProviderNotification` stores the receipt in the table `inbound_messages` with the state `pending`, in the transaction of the notice ID. It returns 204. The received time of the message is the receipt time of the provider. The arrival time of the notice is the maximum, and it is the value if the provider gave no time, so a late redelivery does not move the clock of `EMAIL_INBOUND__MAX_AGE`. If `EMAIL_INBOUND__ENABLED` is `false`, it ignores the receipt, and the SES decoder gives 204 also for a notice with a stored message.
3. The processor (`internal/app/inbound`) takes a due row with `FOR UPDATE SKIP LOCKED` in one statement. The claim adds 1 to `attempts` and sets a lease. Before it takes a row, the claim sets the state `failed` with `fetch_failed` for each due row that has `EMAIL_INBOUND__MAX_ATTEMPTS` attempts or more, so a message that stops the process in each attempt does not come back with no limit. A store error after the parse moves the next attempt with the backoff and never sets the state `failed` in the processor. No transaction is open during the read. The processor reads the content through the content port, checks the size, parses the message, and stores the parts. The store step has the condition `attempts = <claimed attempts>`, so a late instance cannot overwrite a result. The same transaction writes the event `email.inbound.received`.
4. A client with the scope `email:inbound:read` reads the message with the 4 operations of the contract.

The virus verdict `fail` gives the state `failed` with `virus_detected` and no read. A message with another virus verdict is `available`, and the event and the API have the verdict. A consumer treats the content as not scanned if the verdict is not `pass`.

`inboundcontenttest.Run` (F1 to F7) is the contract test suite of the content port. `inboundtest.Run` (S1 to S9) is the contract test suite of the store port. `charsetstest.Run` (C1 to C6) is the contract test suite of the charset port, and the adapter `internal/adapters/charsets` passes it. Each new port has a contract test suite that its adapters pass. `noticestest.Run` has the cases N11 to N17 for the inbound notices. A decoder of a provider with no inbound email sets `Harness.InboundSkipReason`, and the suite skips these cases.

The name check in `internal/archtest/names.go` reads the Go files of the domain, the ports, the application layer, and the handlers with `go/parser`. It fails if an identifier or a string literal has the word `ses`, `sns`, `s3`, `aws`, or `amazon`, or if a file imports an AWS package or `golang.org/x/text`. The list of allowed names is empty. Comments are not checked.

#### Add an inbound provider

1. Add an adapter for the notice (a `Decoder` or a `PayloadDecoder` that gives `domain.InboundReceipt`). If the provider stores large messages, add an adapter for `inboundcontent.Fetcher`.
2. Pass `noticestest.Run` (N11 to N17) and `inboundcontenttest.Run` (F1 to F7) in the tests of the adapters.
3. Add a config section, a provider file, and a map entry in `internal/services/providers.go`. Set `built.content` if the provider has a stored form.
4. Add the adapter rules to `.golangci.yml`. The domain, the ports, the application layer, and the handlers do not change.

### Swap the provider

`EMAIL_PROVIDER` selects the provider. The core allow lists of `internal/archtest/allowed.go` and the depguard allow lists have no module of a provider, and the import test shows that no layer of the core imports an AWS package. A new provider with notifications needs an adapter, a config section, and a map entry. It needs no change in the domain, the ports, the application layer, or the handlers. The test options of the adapters (`sns.WithTestTrust` and `ses.WithEmulatorMessageID`) are for test code only. The import test (`internal/archtest`) fails for a caller in other code.

### The provider map

`internal/services/providers.go` has a map from the value of `EMAIL_PROVIDER` to the config checks and the factory of the adapter. A new provider is a new adapter, a new entry in the map, and a new config section. The domain, the ports, the application layer, and the handlers do not change.

### Add a provider

1. Add the adapter in `internal/adapters/<provider>/`. It implements `mailsender.Sender` and maps each provider error and reply to the domain types. No text of a reply leaves the adapter.
2. Call `sendertest.Run` in its tests with a harness for an emulator or a test server.
3. Add the prefix of the provider SDK to `internal/archtest/forbidden.go`, and to the deny list of each of the 4 layer rules in `.golangci.yml`.
4. Add a config section `EMAIL_<PROVIDER>__*`, a file `internal/services/providers_<provider>.go`, and an entry in the map in `internal/services/providers.go`. Do not change `services.go`.
5. If the provider sends delivery notifications, add a decoder for the port `providernotices`, call `noticestest.Run` in its tests, and return the decoder from the map entry.

### Add a module to the allow list

A person adds a module to `internal/archtest/allowed.go` and to the rule `app` of `.golangci.yml` only if the module is not a provider SDK and not a mail library. The reviewer of the change checks this. A new route in the handlers adds no module to the lists, unless the module is no provider SDK and no mail library. A new module for the handlers goes in the `Handlers` list and in the rule `handlers`. The app layer and the handlers have the list `Transitive`. It has the exact modules that `go list -deps ./internal/app/...` shows. The handlers add `github.com/apapsch/go-jsonmerge`. The domain and the ports have no module and no `Transitive` list, so a `golang.org/x` import there fails the `go list` test and depguard.

## Startup order

1. Config and telemetry. The scope table from the embedded spec. The manifest file and the event type file.
2. PostgreSQL and Valkey. The admin server. `/livez` is 200. `/readyz` is 503.
3. The migrations with an advisory lock: the outbox set, the audit outbox set, the secrets set, then the own set.
4. The provider (it reads its secret), the stores, and the queue. Then the event relay, the audit relay, the retention runner, the revocation listener, and the send workers. The revocation listener reads the stream `events.stream:identity` and removes the cached result of a revoked API token. It stops with the other workers before the Valkey client closes. The readiness does not depend on it. If it cannot read the stream, it logs a warning and tries again.
5. The publishers of the manifest and of the event types. `/readyz` is 200 after both are done. A response of the registry above the size limit stops the publisher with no retry. Then `/readyz` stays 503 until a restart.
6. The public server.

## Transactions

A change of an admin resource writes the resource row and the audit entry in one transaction. A refused change writes an audit entry with the result `denied` or `invalid` in a short transaction of its own, because the transaction of the refused change rolled back. A limit for each principal (`EMAIL_AUDIT__REFUSED_LIMIT_PER_MINUTE`) stops a caller that fills the audit trail. A read writes no audit entry.

## The send path

1. `POST /v1/messages` reads the idempotency key first. A known key with the same request gives the first message. Then it checks the request, the sender rules, and the template, builds the message as a dry run (422 for a header that cannot be written, 413 for a message that is larger than the limit of the provider), and marks the suppressed recipients. In one transaction it writes the message with its recipients, the idempotency key, and the audit entry. After the commit it adds the ID to the queue and tells the relays.
2. PostgreSQL has the state of the message. The Valkey sorted set `email:sendq` has only the IDs and the due times. The reconcile job (each minute) adds the IDs of the messages in the state `queued` or `sending`, so a lost Valkey key loses no message.
3. A worker leases a message with one Lua script, so each instance gets different messages. In a first transaction it locks the row (`FOR UPDATE SKIP LOCKED`), checks the sender rules again (a deleted rule fails the message with `permanent_rejection`), marks the recipients that got a suppression after the send request, sets the state `sending`, and adds 1 to the attempts. Then it builds the message and calls the provider with no transaction open. In a second transaction it writes the result, the recipient states, the new suppressions, the events, and the audit entries. The write succeeds only if the message is still open and has the attempt number of this attempt, so a late result of an attempt whose lease ended does not overwrite a newer result. After the commit it removes the ID from the queue, or sets the time of the retry.
4. Delivery is at least once. A stop after the provider accepts a message and before the second commit gives a second send after the lease. The `Message-ID` is the same for each attempt.

See [Operations](operations.md) for the retry rules and the metrics.

## Telemetry

The service uses OpenTelemetry for the logs, the traces, and the metrics. A log record, a span, and a problem body have no address and no token. The HTTP handler adds the request ID and the trace ID to each problem body.
