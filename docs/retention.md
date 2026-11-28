# Retention

The service runs 4 retention jobs. Each job has a period and an interval. The default values are in the table. The variables are `EMAIL_RETENTION__<JOB>__*` (see [Configuration](configuration.md)).

| Job | What it deletes | Default period |
| --- | --------------- | -------------- |
| `OUTBOX` | The published rows of the event outbox | 72 hours |
| `EVENT_STREAM` | The old entries of the event stream | 72 hours |
| `AUDIT_OUTBOX` | The published rows of the audit outbox | 168 hours |
| `AUDIT_STREAM` | The old entries of the audit stream | 168 hours |

The templates, the sender rules, and the suppressions are not deleted automatically. A person with the right permission deletes them with the API.

A job takes a lock in PostgreSQL, so only one instance runs a job at one time.
