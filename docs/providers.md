# Providers

A provider sends the email. The service has one port for it, `mailsender.Sender`. A provider is an adapter behind this port. The option `EMAIL_PROVIDER` selects the adapter at start. The domain, the ports, the application layer, and the handlers do not know which provider runs.

| Value | Adapter | Delivery notifications |
| ----- | ------- | ---------------------- |
| `smtp` | `internal/adapters/smtp` | No |

The value `ses` comes with the SES adapter in a later issue. A value that is not in this table stops the start. The error names `EMAIL_PROVIDER` and lists the permitted values.

## The port

```go
type Sender interface {
    Send(ctx context.Context, msg OutboundMessage) (domain.SendResult, error)
    Capabilities() Capabilities
}
```

`OutboundMessage` has the message ID, the envelope sender, the envelope recipients, and the RFC 5322 bytes that `domain.BuildMessage` makes. The types of the port are domain types and standard types only.

A provider that accepts a message, also for only some recipients, gives a `domain.SendResult` and no error. The result has the reference of the provider, the `Message-ID` header that the provider sent, and the recipients that it rejected. An error is a `*domain.SendError` or an error of the context. No other error type and no text of the provider leaves an adapter.

| Kind of `SendError` | Meaning | What the service does |
| ------------------- | ------- | --------------------- |
| `transient` | A temporary failure of the send | Retry |
| `provider_unavailable` | An error of the configuration or of the account of the provider, for example authentication or TLS | Retry, write an `error` log record with the reason code, and count the result `provider_error` |
| `permanent` | The provider refuses this message | Each pending recipient fails with `permanent_rejection` |

A rejection of one recipient has the kind `mailbox_gone`, `permanent`, or `transient`. A rejection `mailbox_gone` makes a suppression with the reason `bounce`. A rejection `permanent` does not.

## Message-ID

The service sets `Message-ID` to `<message-id@from-domain>` with the UUID of the message. The value is the same for each attempt. A provider can replace it, and Amazon SES does. The result of the adapter gives the value that the provider sent, and the service keeps it in the column `message_id_header`. A receiver and the later threading use the stored value.

## The contract test suite

The package `internal/ports/mailsender/sendertest` has `Run(t, Harness)`. Each adapter calls it in its tests with a harness for the provider or for an emulator. The cases C1 to C13 check the content of the message, the envelope, the result, the errors, and the limits. A case that needs an optional function of the harness is skipped when the harness has no such function. The harness of the SMTP tests with Mailpit has no `DeferAddress`, because Mailpit cannot give a 4xx reply for one recipient. The run with the test server of the process (`smtptest`) gives all functions and skips no case. The in-memory adapter also passes the suite.

## Add a provider

1. Add `internal/adapters/<provider>/`. It implements `mailsender.Sender` and maps each provider error and reply to the domain types. No text of a reply leaves the adapter.
2. Call `sendertest.Run` in its tests with a harness for an emulator or a test server.
3. Add the SDK prefix to `internal/archtest/forbidden.go` and to the deny lists of `.golangci.yml`. The depguard rule `adapter-<provider>` is there for the adapters of this repository.
4. Add a config section `EMAIL_<PROVIDER>__*` and an entry in the map `providers` of `internal/services/providers.go`.
5. If the provider sends delivery notifications, add a decoder for the port of the delivery notifications (a later issue).

## SMTP

The SMTP adapter uses `net/smtp` and sends the RFC 5322 bytes with the `DATA` command. It makes one connection for each send.

| Variable | Default | Rule |
| -------- | ------- | ---- |
| `EMAIL_SMTP__HOST` | none | Required |
| `EMAIL_SMTP__PORT` | `587` | 1 to 65535 |
| `EMAIL_SMTP__TLS` | `starttls` | `starttls`, `implicit`, or `none` |
| `EMAIL_SMTP__ALLOW_INSECURE` | `false` | Must be `true` for `TLS=none` |
| `EMAIL_SMTP__USERNAME` | empty | An empty value sends with no authentication. A user name needs TLS |
| `EMAIL_SMTP__PASSWORD_SECRET` | `smtp/password` | The name of the secret with the password |
| `EMAIL_SMTP__HELO_NAME` | the host name | The name in the `EHLO` command |
| `EMAIL_SMTP__CA_FILE` | empty | A PEM file with the root certificates. The default is the roots of the system |
| `EMAIL_SMTP__TIMEOUT` | `30s` | 1 s to 120 s. The limit of one send |
| `EMAIL_SMTP__MAX_MESSAGE_BYTES` | `10485760` | 4 MiB to 100 MiB |

- TLS uses version 1.2 or later and checks the host name. The mode `none` has no TLS and needs `ALLOW_INSECURE=true`. Use it for a test server such as Mailpit only.
- Authentication is `PLAIN` and only on a TLS connection.
- The password is in the secrets store (see [Operations](operations.md)). The adapter reads it at start and keeps it in memory.

### The map of the errors

| Reply or error | Result |
| -------------- | ------ |
| A TLS error, `530`, `534`, `535`, or `538` | `provider_unavailable` with the reason `tls_failed` or `auth_failed` |
| A `4xx` reply to `MAIL`, `DATA`, or the end of data | `transient` |
| A timeout or a network error | `transient` with the reason `timeout` or `connection_failed` |
| A `4xx` reply to `RCPT` | A `transient` rejection of the recipient |
| A `530`, `534`, `535`, or `538` reply to `RCPT` | `provider_unavailable` with the reason `auth_failed` |
| A `5xx` reply to `RCPT` with an enhanced code 5.7.x, for example `554 5.7.1 relay access denied` | `provider_unavailable` with the reason `policy_refused`. The relay or the account refuses, not the recipient. The worker tries again |
| A `5xx` reply to `RCPT` with the code 5.1.1, 5.1.2, 5.1.3, 5.1.6, or 5.1.10 | A `mailbox_gone` rejection |
| Another `5xx` reply to `RCPT` | A `permanent` rejection |
| A `5xx` reply to `AUTH` | `provider_unavailable` with the reason `auth_failed` |
| A `4xx` reply to `AUTH`, a reset connection, a timeout, or an end of file at `AUTH` | `transient`, with the reason `temporary_failure`, `connection_failed`, or `timeout` |
| A `5xx` reply to `MAIL`, `DATA`, or the end of data | `permanent` |
| The `SIZE` value of the server is less than the message | `permanent` with the reason `message_too_large`, and no `DATA` |

If the server rejects each recipient, the adapter sends no `DATA` and returns the rejections with no error.

### No text of a reply

A reply often has the address of the recipient, for example `550 5.1.1 <a@example.test>: Recipient address rejected`. The adapter keeps only the code of the reply and the enhanced status code. The text of a `SendError` has the kind and a fixed reason code. No log record, span, event, or audit entry has a text of a reply.

### No delivery notification

An SMTP server reports only that it accepted the message. A message stays `sent` after a send. The SES adapter gives the other states in a later issue.
