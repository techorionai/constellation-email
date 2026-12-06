# Configuration

The service reads environment variables with the prefix `EMAIL_`. A double underscore (`__`) is a level of the config.

| Variable | Default | Rule |
| -------- | ------- | ---- |
| `EMAIL_LOG_LEVEL` | `info` | |
| `EMAIL_HTTP__ADDR` | `:8080` | The public server |
| `EMAIL_HTTP__TRUSTED_PROXIES` | empty | A comma list of CIDR prefixes. The default ignores `X-Forwarded-For` |
| `EMAIL_ADMIN__*` | `:9090` | The admin server (`health.Config`) |
| `EMAIL_DATABASE__*` | | PostgreSQL (`clients/postgres.Config`). `MAX_CONNS` must be 10 plus the number of send workers or more (14 for the default 4 workers). The CLI subcommands set `lock_timeout` and `statement_timeout` on their own connections. A value in the query of `EMAIL_DATABASE__URL` has priority |
| `EMAIL_VALKEY__*` | | Valkey (`clients/valkey.Config`). Use the key prefix `email` |
| `EMAIL_AUTH__*` | | The JWT verifier (`auth/jwt.Config`). `ISSUER` is required |
| `EMAIL_AUTH__INTROSPECT__*` | cache `30s` | The verifier of personal API tokens. The cache time is 1 s to 60 s. A revoked token stops within seconds when the revocation listener reads the stream of the identity service. The cache time is the upper limit when the listener cannot read |
| `EMAIL_AUTH__INTROSPECT__REVOCATION__POLL_INTERVAL` | `1s` | The time between two reads of the stream `events.stream:identity` by the revocation listener. The range is 200 ms to 10 s |
| `EMAIL_CLIENT__*` | | The client credentials of the service (`auth/clientcred.Config`) |
| `EMAIL_IDENTITY__*` | | The identity client (`clients/identity.Config`) |
| `EMAIL_EVENTS__*` | | The events client (`clients/events.Config`) |
| `EMAIL_AUDIT__REFUSED_LIMIT_PER_MINUTE` | `60` | 1 to 10000 |
| `EMAIL_RETENTION__{OUTBOX,EVENT_STREAM,AUDIT_OUTBOX,AUDIT_STREAM}__*` | `72h`, `72h`, `168h`, `168h` | `retention.Config` |
| `EMAIL_RETENTION__MESSAGES__*` | `24h` | `retention.Config`. The period counts from the send time of a message |
| `EMAIL_RETENTION__IDEMPOTENCY_KEYS__*` | `24h` | `retention.Config` |
| `EMAIL_RETENTION__PROVIDER_NOTIFICATIONS__*` | `72h` | `retention.Config`. The IDs of the provider notifications. With the provider `ses`, the period must be more than `EMAIL_SES__SNS__MAX_AGE` |
| `EMAIL_RETENTION__INBOUND_MESSAGES__*` | `72h` | `retention.Config`. The inbound messages. The period counts from the receive time. `EMAIL_INBOUND__MAX_AGE` must be less than the period |
| `EMAIL_INBOUND__ENABLED` | `false` | Turns on the storage of received messages. If it is `false`, the service ignores a receipt (204) |
| `EMAIL_INBOUND__MAX_MESSAGE_BYTES` | `41943040` | 1 MiB to 40 MiB. A larger raw message fails with `too_large` |
| `EMAIL_INBOUND__CONCURRENCY` | `1` | 1 to 8. The number of processors. The pool `EMAIL_DATABASE__MAX_CONNS` must also have this number of connections if inbound email is on |
| `EMAIL_INBOUND__POLL_INTERVAL` | `5s` | 10 ms to 1 minute |
| `EMAIL_INBOUND__MAX_ATTEMPTS` | `10` | 1 to 100. A message that has this number of attempts and is due again (for example, a process that stopped in each attempt) fails with `fetch_failed` at the next claim |
| `EMAIL_INBOUND__MAX_AGE` | `24h` | 1 hour to 48 hours. After this time from the receive time (the time that the provider gave, and not later than the arrival of the notice), a message that the processor cannot read fails with `fetch_failed` |
| `EMAIL_INBOUND__PROCESS_TIMEOUT` | `5m` | 30 s to 15 minutes. The limit of the read and the parse of one message |
| `EMAIL_INBOUND__ATTACHMENT_CONCURRENCY` | `4` | 1 to 16. The number of attachment reads at the same time |
| `EMAIL_PROVIDER` | none | Required. `smtp` or `ses` |
| `EMAIL_SMTP__*` | | The SMTP provider. Read only if the provider is `smtp`. See [Providers](providers.md) |
| `EMAIL_SES__*` | | The SES provider. Read only if the provider is `ses`. `EMAIL_SES__REGION` and `EMAIL_SES__SNS__TOPIC_ARNS` are required. `EMAIL_SES__INBOUND__*` has the S3 settings of inbound email. See [Providers](providers.md) |
| `EMAIL_SECRETS__MASTER_KEY_FILE`, `EMAIL_SECRETS__MASTER_KEY_ID`, `EMAIL_SECRETS__PREVIOUS_KEYS_FILE` | none | `secrets.Config`. The key and the key ID are required. See [Operations](operations.md) |
| `EMAIL_WORKER__CONCURRENCY` | `4` | 1 to 64 |
| `EMAIL_WORKER__POLL_INTERVAL` | `1s` | 10 ms to 1 minute |
| `EMAIL_WORKER__LEASE` | `2m` | More than the time limit of the provider plus 30 seconds |
| `EMAIL_WORKER__RECONCILE_INTERVAL` | `1m` | 1 s to 1 hour |
| `EMAIL_WORKER__RETRY__BASE`, `__MAX`, `__ATTEMPTS` | `30s`, `30m`, `8` | The attempts are 1 to 20 |
| `EMAIL_WORKER__MAX_AGE` | `12h` | 1 hour or more. Less than `EMAIL_RETENTION__MESSAGES__PERIOD` |

## Start checks

The start fails before any connection if one of these checks fails. Each error names the variable.

- `EMAIL_PROVIDER` is not a key of the provider map. The error lists the permitted values.
- A value of the provider section is not valid, for example a missing `EMAIL_SMTP__HOST`, `EMAIL_SMTP__TLS=none` with no `EMAIL_SMTP__ALLOW_INSECURE=true`, a missing `EMAIL_SES__REGION`, a missing `EMAIL_SES__SNS__TOPIC_ARNS`, or an `http` value of `EMAIL_SES__ENDPOINT` with no `EMAIL_SES__ALLOW_INSECURE=true`.
- With the provider `ses`, `EMAIL_RETENTION__PROVIDER_NOTIFICATIONS__PERIOD` is not more than `EMAIL_SES__SNS__MAX_AGE` plus 5 minutes (the future clock skew) plus `EMAIL_RETENTION__PROVIDER_NOTIFICATIONS__INTERVAL` (the purge interval, 1 hour by default). A replay that is older than the maximum age fails the age check, so the table of the IDs must keep each ID for longer than that time.
- `EMAIL_WORKER__LEASE` is not more than the time limit of the provider plus 30 seconds.
- `EMAIL_WORKER__MAX_AGE` is not less than the retention period of the messages.
- `EMAIL_DATABASE__MAX_CONNS` is less than 10 plus the number of send workers, plus `EMAIL_INBOUND__CONCURRENCY` if inbound email is on.
- `EMAIL_INBOUND__MAX_AGE` is not less than `EMAIL_RETENTION__INBOUND_MESSAGES__PERIOD`.
- With the provider `ses`, `EMAIL_SES__INBOUND__S3_TIMEOUT` is not less than `EMAIL_INBOUND__PROCESS_TIMEOUT` (this check also runs with no bucket). With a bucket, a value of the S3 settings is not valid, for example no region, a `EMAIL_SES__INBOUND__S3_ENDPOINT` that is not a URL, or an `http` value of it with no `EMAIL_SES__ALLOW_INSECURE=true`.

After the connection, the start also fails if the provider cannot read its secret, or if the limits of the provider are too low. The provider must send to 50 recipients and send 4 MiB or more. A send gives 413 `content_too_large` if the built message is larger than the limit of the provider. The default limit of the SMTP provider (10 MiB) lets a message with 2 MiB of text and 2 MiB of HTML pass, also with the quoted-printable encoding. A lower limit gives 413 for such a message. The lease of the worker must be more than the time limit of the provider plus a margin. A time limit of `0` means the default of 30 seconds.

## The audience

The code sets the audience `email` for the JWT verifier and for the introspection verifier. The variables `EMAIL_AUTH__AUDIENCE` and `EMAIL_AUTH__INTROSPECT__AUDIENCE` have no effect. A wrong value would let the tokens of another service in.

## Valkey

The Valkey user of the service needs the key pattern `~email:*`, the command rule of platform-go, the commands `EVAL` and `EVALSHA` for the lease script of the send queue, the 2 event stream selectors, and the selector of the audit producer. The provisioner of `constellation-deploy` sets them. The app `email` must be in `audit.apps`.

The 2 event stream selectors are the text of `ACLSelectors("email", ReadStreams("identity"))` of platform-go v0.17.0:

```txt
(~events.stream:email +xadd +xtrim) (%R~events.stream:identity +xrange +xinfo|stream)
```

The first selector lets the service write and trim its own stream only. The second selector gives read access to `events.stream:identity` for the revocation listener. It has `XRANGE` and `XINFO STREAM` only. The service consumes no event stream, so it has no consumer group commands (`XREADGROUP`, `XACK`, and others) on any stream.

## The client

The client `email` in the clients file of identity needs the role `events:producer`, so that the service can register its event types.
