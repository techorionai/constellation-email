# Retention

The service runs 7 retention jobs. Each job has a period and an interval. The default values are in the table. The variables are `EMAIL_RETENTION__<JOB>__*` (see [Configuration](configuration.md)).

| Job | What it deletes | Default period |
| --- | --------------- | -------------- |
| `OUTBOX` | The published rows of the event outbox | 72 hours |
| `EVENT_STREAM` | The old entries of the event stream | 72 hours |
| `AUDIT_OUTBOX` | The published rows of the audit outbox | 168 hours |
| `AUDIT_STREAM` | The old entries of the audit stream | 168 hours |
| `MESSAGES` | Each message and its recipients, and its entry in the queue. The period counts from the send time. A message in the state `queued` or `sending` is not deleted | 24 hours |
| `IDEMPOTENCY_KEYS` | The idempotency keys | 24 hours |
| `PROVIDER_NOTIFICATIONS` | The IDs of the provider notifications. The service ignores a second notification with the same ID, as long as the ID is in the table | 72 hours |

With the provider `ses`, the period of `PROVIDER_NOTIFICATIONS` must be more than `EMAIL_SES__SNS__MAX_AGE` (default 1 hour). The service refuses a notification that is older than the maximum age, so it can forget an ID after that age. The start fails if the period is not longer.

The templates, the sender rules, and the suppressions are not deleted automatically. A person with the right permission deletes them with the API.

A message has the subject and the text of the send for 1 day. This is personal data in PostgreSQL. After the period, a read of the message gives 404 `message_not_found`.

The age limit of the worker (`EMAIL_WORKER__MAX_AGE`, default 12 hours) is less than the period of the job `MESSAGES`. A message that the worker did not send gets the state `failed` with `expired` before the job deletes it, so the caller sees the state and the event.

A job takes a lock in PostgreSQL, so only one instance runs a job at one time.
