# Development

## Commands

| Task | Command |
| ---- | ------- |
| Lint | `test -z "$(gofmt -l .)" && go vet ./... && golangci-lint run` |
| Unit tests | `go test -race ./...` |
| Integration tests | `TESTCONTAINERS_RYUK_CONNECTION_TIMEOUT=5m TESTCONTAINERS_RYUK_RECONNECTION_TIMEOUT=5m go test -race -tags=integration -timeout 40m ./...` |
| Generate the server code | `go generate ./...` |

The option `-race` needs a C compiler. A machine with no compiler runs the tests without it. The CI runs them with `-race`.

The integration tests need Docker. They start PostgreSQL, Valkey, the identity image, the events image, and Mailpit. The first run pulls the images. Each integration test file has the build tag `integration`.

The two `TESTCONTAINERS_RYUK_*` variables keep the reaper container of testcontainers alive while the packages run in parallel processes. Without them, a package that starts late can find the reaper in the state `removing`.

To check a test that was unstable, run it many times, for example: `go test -race -tags=integration -count=20 -run 'TestSendI6_RetryUntilMailpitReturns' ./internal/services`. A single pass does not show a fix for a race.

## Code generation

`internal/handlers/http/gen/email.gen.go` comes from `api/openapi/Constellation.Email.openapi.yaml` with `oapi-codegen`. The CI runs `go generate ./...` and fails if the work tree changes.

## Update the contract

1. Copy these files from a release tag of `constellation-contracts` into `api/openapi/`:
   - `generated/openapi/Constellation.Email.openapi.yaml`,
   - `services/email/manifest.json` as `email-manifest.json`,
   - `generated/event-types/email.event-types.json` as `email-event-types.json`.
2. Write the tag in `api/openapi/CONTRACTS_VERSION`.
3. Run `go generate ./...`.
4. Run the tests.

Do not change the copies by hand. A change goes into `constellation-contracts` first.

## The import test

`internal/archtest` has the check of the provider independence rule (see [Architecture](architecture.md)). The function `Check` runs `go list -deps -json` for the packages of a layer and compares each dependency, also an indirect dependency, with the rule. The tests are in `imports_test.go` and `lists_test.go`. The test needs the Go tool at test time.

The test fixtures are in `internal/archtest/testdata/`. They use the standard library, or a nested module with its own `go.mod` and a `replace` to a local fake module. `go mod tidy` ignores `testdata/`, so a fixture that imports a module that is not in `go.mod` would give a load error, not an import failure.

## Dockerfile

The build stage uses `golang:1.27.4-alpine`. The final stage uses `gcr.io/distroless/static-debian12:nonroot`. Both images are pinned by digest. The entry point is `/email`. The container exposes the ports 8080 and 9090. The image workflow builds the image on each pull request and pushes it on a version tag.

## The fixtures of the tests

The package `resources/test/testserver` starts one network with:

- one PostgreSQL container with the databases `identity` and `events`, and one new database for each email service,
- one Valkey container,
- the identity image `ghcr.io/techorionai/constellation-identity:0.9.1`,
- the events image `ghcr.io/techorionai/constellation-events:0.2.1`,
- Mailpit (`axllent/mailpit:v1.34.0`), the SMTP test server. It accepts recipients of the domain `example.test` only and rejects each other recipient with the reply `550 5.1.0`.

The clients file of identity has these clients:

| Client | Role | Use |
| ------ | ---- | --- |
| `email` | `events:producer` | The client of the service under test |
| `events` | none | The manifest of the events service |
| `admin-svc` | `email:admin` | All email scopes |
| `sender-svc` | `email:sender` | Send, read own messages, read templates |
| `viewer-svc` | `email:viewer` | Read all |
| `other-svc` | `email:sender` | A sender of another app, to test the read rule |
| `noroles-svc` | none | A client with no role |
| `reader-svc` | `events:reader` | Reads the event catalog |

`SpanCapture` keeps the finished spans in memory. `WithPanicRoute` adds a test route that panics. `NewStreamReader` reads the event stream and the audit stream. `NewProxy` makes a TCP proxy that a test stops to make PostgreSQL not available. `NewTCPProxy` makes the same proxy for the SMTP server. A test stops it to make the provider not available, or sets `SetBlackhole` to make the provider accept a connection and give no answer.

Mailpit shows the header `To` and not the envelope. A test that needs the envelope uses the SMTP server of the test process, `internal/adapters/smtp/smtptest`. It records the sender and the recipients, and it gives the replies that a test sets, for example `550 5.1.1` with the address in the text. It can also serve STARTTLS, implicit TLS, and `AUTH PLAIN`.

The unit tests use the in-memory adapters (`internal/adapters/memory`, `internal/adapters/memorysender`) and the contract test suite. The package `internal/ports/mailsender/sendertest` is the suite. Run it in the tests of each new provider.

## Inbound email tests

The S3 tests use the MiniStack emulator (`ministackorg/ministack:1.5.45`, the same tag as the SES tests). The spike of the plan ran `PutObject` and `GetObject` with path-style addresses and a `Range` header on this tag, and it gives the expected result. The emulator does not receive mail, so the service tests post signed SNS notices that `resources/test/snstest` builds (`SESReceivedPayload`). `testserver.WithInbound(bucket, prefix, s3Endpoint)` turns on inbound email and sets the S3 store and its endpoint. The unit tests use `memory.NewInbound` (the store) and `memory.NewContent` (the content store). Run the contract test suites in the tests of each new adapter: `noticestest.Run` (N1 to N17), `inboundcontenttest.Run` (F1 to F7), and `inboundtest.Run` (S1 to S9), and `charsetstest.Run` (C1 to C6). The Go fuzz test `FuzzParseInbound` has the messages of the parser tests as its seed corpus. Run it with `go test ./internal/domain -run xxx -fuzz FuzzParseInbound -fuzztime 30s`.
