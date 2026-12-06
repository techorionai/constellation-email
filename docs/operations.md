# Operations

## Secrets

The provider credentials are in the secrets store of `platform-go`. The store keeps each value with envelope encryption in the table `platform_secrets` of PostgreSQL. The master key comes from `EMAIL_SECRETS__MASTER_KEY_FILE` and `EMAIL_SECRETS__MASTER_KEY_ID`. `EMAIL_SECRETS__PREVIOUS_KEYS_FILE` has the keys for a rotation.

The binary has two subcommands. Each reads its config from the same variables as the service, but it needs only the database and the master key.

```sh
email secrets put [--timeout <duration>] smtp/password < password.txt
email secrets delete [--timeout <duration>] smtp/password
```

- `put` reads the value from the standard input, so the value is not in the shell history and not in the list of processes. It removes one final newline.
- A name matches `^[a-z0-9][a-z0-9._:/-]{0,199}$`. A value has 1 byte to 64 KiB.
- Each command writes one audit entry (`email:secret:put` or `email:secret:delete`) with the actor `operator`. The entry has the name and no value.
- The service reads the secret at start only. Restart the service after a change.
- The commands run no migration. Start the email service once before the first command, so that the migrations run. See "A CLI command stops with a migration error".
- The commands have a time limit. See "Time limit of the CLI commands".

If `EMAIL_SMTP__USERNAME` is set and the secret does not exist, the start fails. The error names the secret and the command.

## Sender rules

An operator can manage sender rules with the binary. The subcommands use the same application commands as the API, so the same checks and audit entries apply. They need only the `EMAIL_DATABASE__` variables. They run no migration. Start the email service once before the first command, so that the migrations run. See "A CLI command stops with a migration error". They have a time limit. See "Time limit of the CLI commands".

```sh
docker compose run --rm -T email sender-rules create [--timeout <duration>] --app helpdesk --kind address --value support@example.com
docker compose run --rm -T email sender-rules list [--timeout <duration>] [--app helpdesk]
docker compose run --rm -T email sender-rules delete [--timeout <duration>] --id <uuid>
```

| Subcommand | Output on stdout | Exit codes |
| ---------- | ---------------- | ---------- |
| `sender-rules create --app A --kind K --value V` | `created <id>` or `exists <id>` | 0 success or exists. 1 validation error or other error. 2 usage error. |
| `sender-rules list [--app A]` | One line for each rule: `<id> <app> <kind> <value>` | 0 success. 1 error. 2 usage error. |
| `sender-rules delete --id <uuid>` | `deleted` | 0 success. 1 rule not found or other error. 2 usage error. |

- A rule that exists is not an error. The `create` subcommand prints `exists <id>` and exits 0. It writes no audit entry for the duplicate.
- The `list` subcommand reads all pages. With no `--app`, it prints the rules of all apps.
- Each change writes an audit entry with the actor `operator` and `details.origin` `cli`. The entry reaches the audit stream when an email instance runs.
- The `docker compose run` form starts the dependencies of the email service. Add `--no-deps` for a stack that runs.

## Time limit of the CLI commands

The subcommands `sender-rules create`, `sender-rules list`, `sender-rules delete`, `secrets put`, and `secrets delete` have a total time limit.

- The flag is `--timeout <duration>`, for example `--timeout 90s`. It goes after the subcommand and before the other flags and arguments. For `secrets`, it goes before the name.
- The default is `60s`. The range is `1s` to `10m`. A value out of the range gives the usage text and exit code 2.
- A command ends in the `--timeout` time plus 2 seconds or less.
- Each connection of a command has the PostgreSQL settings `lock_timeout` and `statement_timeout`. The value is the `--timeout` value, with a maximum of 30 seconds. A value in the query of `EMAIL_DATABASE__URL` has priority. The service does not use these settings.
- When the limit ends, the command writes `<subcommand>: time limit <duration> passed while <step>. Another session can hold a lock. See docs/operations.md.` on stderr and exits with code 1. The step is `connect`, `migration check: <table>`, or `command`.
- For `secrets put`, the time limit and the signals also apply to the read of the value from the standard input.
- The CLI commands need `EMAIL_DATABASE__URL` in the URL form (`postgres://...`). The key/value form is not supported. The commands keep the query of the URL and add `lock_timeout` and `statement_timeout` if they are not in it.
- A first `SIGINT` or `SIGTERM` stops the command with the text `<subcommand>: stopped by a signal while <step>.` and exit code 1. A second signal ends the process at once.

### A CLI command does not end

A time limit message means that a step waited too long. The usual cause is a lock that another session holds. To find the session, run these queries in the database `email`.

```sql
SELECT pid, application_name, state, wait_event_type, wait_event, backend_start, query
FROM pg_stat_activity WHERE datname = 'email';

SELECT l.pid, l.locktype, l.mode, l.granted, l.relation::regclass, a.state, a.query
FROM pg_locks l JOIN pg_stat_activity a USING (pid) WHERE a.datname = 'email' AND NOT l.granted;
```

A session with `granted = true` on the same object holds the lock. Check that the session is old and not in use, for example the backend of a command that stopped. Then end it with `SELECT pg_terminate_backend(<pid>)`. Do not end a session of a running email service.

### A CLI command stops with a migration error

The commands run no migration, because the service owns the migrations. They read the version of each of the 4 migration sets and make no change.

- `<subcommand>: migration set <table> is not current. Start the email service first, then run the command again.` The set is not at the newest version, or the database is new. Start the email service once. It runs the migrations at start. On the Compose stack of `constellation-deploy`, the service starts before the commands.
- `<subcommand>: migration set <table> has a dirty version <v>. See docs/operations.md.` A migration stopped before it ended. See "A migration set has a dirty version".

### A migration set has a dirty version

A dirty version means that a migration file started and did not end. The service does not start with a dirty version. Read the log of the last start of the service. It names the failed migration. Fix the cause. Then restore the database by hand to the state of the version before the failed migration, and set `dirty` to `false` in the table of the set. Do not set `dirty` to `false` before you check the state of the database.

## The queue

The service keeps each message in PostgreSQL. PostgreSQL has the state. A Valkey sorted set (`email:sendq`) has the IDs of the messages and the time when each is due. Valkey has no backup, so a lost key loses no message: the reconcile job puts the IDs back.

- `EMAIL_WORKER__CONCURRENCY` workers (default 4) read the queue each `EMAIL_WORKER__POLL_INTERVAL` (default 1 s).
- A worker leases a message for `EMAIL_WORKER__LEASE` (default 2 minutes). The lease must be longer than the time limit of the provider plus 30 seconds. If the worker stops, the lease ends and another instance sends the message.
- The reconcile job runs each `EMAIL_WORKER__RECONCILE_INTERVAL` (default 1 minute). It adds each message in the state `queued` or `sending` to the queue. A message that is in the queue does not change.
- The lease script needs the Valkey commands `EVAL` and `EVALSHA`. The default rule of the Valkey user in `constellation-deploy` refuses them. Add the service to `VALKEY_SCRIPTING_SERVICES`. If the commands are refused, the queue gives `NOPERM` and the service sends no message. Valkey applies the key rule `~email:*` to the keys of the script.

## Delivery is at least once

A worker can stop after the provider accepts a message and before the service writes the result. Then the service sends the message a second time after the lease. A security notice that is lost is worse than one that arrives twice. The `Message-ID` header is the same for each attempt, so a receiver can find the copy.

## Retries

| Case | What the service does |
| ---- | --------------------- |
| `transient` error, `provider_unavailable` error, or a transient rejection of a recipient | A retry after `min(max, base * 2^(attempt-1))` with full jitter |
| A permanent rejection of a recipient | The recipient fails. The other recipients go on |
| A permanent error | Each pending recipient fails with `permanent_rejection` |
| The last attempt | Each pending recipient fails. The message gets `attempts_exhausted` if no permanent rejection occurred |
| A message older than `EMAIL_WORKER__MAX_AGE` | Each pending recipient fails. The message gets `expired`, and the service does not call the provider |
| A message over the limit of the provider | `permanent_rejection`, and the service does not call the provider |

The defaults are base 30 s (`EMAIL_WORKER__RETRY__BASE`), maximum 30 minutes (`__MAX`), and 8 attempts (`__ATTEMPTS`, 1 to 20). 8 attempts take about 2 hours. A retry sends only to the recipients that are still pending.

## Inbound messages

The processor reads the table `inbound_messages` each `EMAIL_INBOUND__POLL_INTERVAL`. The command that stores a notice wakes it. A message has the state `pending`, `available`, or `failed`.

| Failure code | Meaning | What to do |
| ------------ | ------- | ---------- |
| `fetch_failed` | The processor did not finish the message in `EMAIL_INBOUND__MAX_ATTEMPTS` attempts or in `EMAIL_INBOUND__MAX_AGE`. The cause is a content read that fails, or a process that stops during the parse | Check the IAM policy (`s3:GetObject`), the bucket name, and the network. The log has the reason code (`access_denied`, `no_bucket`, `throttled`, `timeout`) |
| `content_not_found` | The object does not exist | Check the S3 lifecycle rule and the object key prefix |
| `too_large` | The message is larger than `EMAIL_INBOUND__MAX_MESSAGE_BYTES` | Raise the limit, or ignore the message |
| `content_refused` | The reference is not permitted, or the provider has no stored form | Set `EMAIL_SES__INBOUND__S3_BUCKET` and `EMAIL_SES__INBOUND__S3_PREFIX` |
| `unreadable` | The header block is not valid | None. The message is not usable |
| `virus_detected` | The provider gave the virus verdict `fail` | None. The service did not read the content and deleted the raw bytes |

To find a lost message: list the rows with `state = 'failed'` or with a `pending` state that is older than `EMAIL_INBOUND__MAX_AGE`. The service writes a `warn` log record for each failed message with the ID and the code, and no address and no subject. A wrong bucket policy or IAM policy gives `fetch_failed` after 24 hours. The counter and the `warn` log show it before this limit. The retention job deletes the rows after 72 hours.

Two or more instances can run. Each takes a row with a lease of `EMAIL_INBOUND__PROCESS_TIMEOUT` plus 1 minute. If an instance stops, the lease ends and another instance reads the message again.

## Metrics and logs

| Name | Type | Attributes |
| ---- | ---- | ---------- |
| `constellation.email.messages` | Counter | `provider`, `result` (`sent`, `partially_sent`, `failed`, `suppressed`, `retry`, `provider_error`) |
| `constellation.email.send.duration` | Histogram | `provider` |
| `constellation.email.queue.depth` | Gauge | none |
| `constellation.email.messages.accepted` | Counter | none |
| `constellation.email.inbound_messages` | Counter | `result` (`available`, `failed`, `retry`, `discarded`, `error`) |
| `constellation.introspect.revocations` | Counter | `outcome` (`forgotten`, `not_cached`, `ignored`, `bad_entry`, `poll_error`) |

Each call of the provider has a span `email.send` with the attributes `email.provider`, `email.failure_kind`, and `email.failure_reason`.

The result `provider_error` means that the configuration or the account of the provider has an error, for example a wrong password or a TLS error. The service writes an `error` log record with the provider, the kind, and the reason code (`auth_failed`, `tls_failed`). The messages stay in the queue and retry. If the error stays for more than about 2 hours, the queued messages fail with `attempts_exhausted`. A log record, a span, an event, and an audit entry have no address, no subject, no content, and no text of the provider.
