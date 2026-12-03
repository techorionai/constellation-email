# Events and audit

## Events

The service registers 7 event types with the events service at start. They are the message events of the contract (`email.message.*`). The admin resources (templates, sender rules, and suppressions) write no events. The service writes the 3 events of the send path and the 3 events of the delivery notifications.

| Event type | When | Data |
| ---------- | ---- | ---- |
| `email.message.sent` | An attempt where the provider accepted 1 or more recipients | `messageId`, `senderApp`, `recipientCount` (the recipients that the provider accepted in this attempt), `attempt` |
| `email.message.failed` | An attempt where 1 or more recipients became `failed` | `messageId`, `senderApp`, `recipientCount` (the recipients that became `failed`), `attempt`, `failureCode` |
| `email.message.suppressed` | Each recipient has a suppression, at the send request or when the worker sends | `messageId`, `senderApp`, `recipientCount` |

| `email.message.delivered` | A delivery notification changed 1 or more recipients to `delivered` | `messageId`, `senderApp`, `recipientCount` (the recipients that changed) |
| `email.message.bounced` | A bounce notification changed 1 or more recipients to `bounced` | `messageId`, `senderApp`, `recipientCount`, `bounceType` (`permanent`, `transient`, or `undetermined`) |
| `email.message.complained` | A complaint notification changed 1 or more recipients to `complained` | `messageId`, `senderApp`, `recipientCount` |
| `email.inbound.received` | The service stored and parsed an inbound message that has no virus verdict `fail` | `inboundMessageId`, `recipientCount`, `sizeBytes`, `attachmentCount`, `hasText`, `hasHtml`, `isReply`, `autoSubmitted`, `verdicts` |

The state rules of the recipients are in [API](api.md). A notification that changes no recipient writes no event. This stops two events when the 2 forms of SES notifications send the same event. A duplicate notification also writes no event. The service keeps the ID of each notification for the retention period of `PROVIDER_NOTIFICATIONS`, and it ignores a second notification with the same ID.

The subject of an event is `messages/<id>`. The subject of `email.inbound.received` is `inbound-messages/<id>`. Its data has no address, no subject, no header value, no `Message-ID`, and no content. A consumer reads the message with `InboundMessages_get`. The service gives no event for a message that it cannot read or parse, or that has the virus verdict `fail`. For another virus verdict, the consumer checks `verdicts.virus`. An event has no address, no subject, and no content. The event is in the transaction that changes the message, so a lost commit loses no event.

The service is not ready until the registration is done.

## Audit

Each change of an admin resource writes one audit entry in the transaction of the change. The entry has the action, the target, and the result.

| Action | Target type | Details |
| ------ | ----------- | ------- |
| `email:template:create` | `template` | `key` |
| `email:template:update` | `template` | `templateId`, `changedFields` |
| `email:template:delete` | `template` | `templateId`, `key` |
| `email:sender_rule:create` | `sender_rule` | `ruleId`, `app`, `kind`, and `value` only for the kind `domain`. `origin` `cli` for a subcommand |
| `email:sender_rule:delete` | `sender_rule` | `ruleId`, `app`, `kind`, and `value` only for the kind `domain`. `origin` `cli` for a subcommand |
| `email:suppression:create` | `suppression` | `suppressionId`, `reason` |
| `email:suppression:delete` | `suppression` | `suppressionId`, `reason` |
| `email:message:send` | `message` | `messageId`, `recipientCount`, `suppressedCount`, and `templateKey` for a template send |
| `email:suppression:create` by the worker | `suppression` | `suppressionId`, `reason` (`bounce`), `source` (`send_result`). The actor is the client of the service |
| `email:suppression:create` by a provider notification | `suppression` | `suppressionId`, `reason` (`bounce` or `complaint`), `source` (`provider_notification`). The actor is the client of the service |
| `email:provider_notification:receive` | `message` | `provider`, `change` (`delivered`, `bounced`, or `complained`), `recipientCount`, and `suppressionIds` if a suppression was made. The actor is the client of the service. A notification that changes nothing writes no entry |
| `email:secret:put`, `email:secret:delete` | `secret` | `secretName`, `origin`. The actor is `operator`. See [Operations](operations.md) |

The target ID is the UUID of the resource. The result is `success` for a change.

A request that is refused writes one more kind of entry:

- `denied`: the token has not the scope of a write operation.
- `invalid`: the request is not valid, for example a duplicate, a missing resource, or a body that fails the checks. A refused send (400, 409, 413, or 422) writes one `invalid` entry. A send by a caller with no `email:message:send` permission writes one `denied` entry.

A `denied` or `invalid` entry has the action of the operation, the code of the reason, and the ID of the path. It has no field of the request body. The entry is written in a short transaction of its own. A limit for each principal (`EMAIL_AUDIT__REFUSED_LIMIT_PER_MINUTE`, default 60) drops the entries over the limit. The first dropped entry in a window gives a warn log record.

## No address in audit entries

The notification entries have the message ID and the suppression IDs only. An address is personal data, and the audit trail keeps entries for 7 days by default. No suppression entry has an address. A sender rule of the kind `address` has no `value` in the entry. A refused request has no field of the body. The entry of a send has no address, no subject, and no content. The worker writes no audit entry for the result of a send. A suppression that a send result makes is a change, so it has an entry with no address. A read, including the lookup of a suppression, writes no entry.

## Audit of inbound email

| Action | Target type | Details |
| ------ | ----------- | ------- |
| `email:provider_notification:receive` | `inbound_message` | `provider`, `change` (`inbound_received`). The service writes it for a new received message. No address |
| `email:inbound_message:read` | `inbound_message` | `operation` (the operation ID), `result` (`success` or `not_found`). No address, no subject, no file name, and no content |

Each read operation writes one `email:inbound_message:read` entry: `get`, `getRaw`, `getAttachment`, and `list` with no page token. A `list` request with a page token writes no entry. A `list` entry has no target ID and has `resource: inbound_message` in the details. The entry for an inbound message that does not exist has the audit result `invalid` and the detail `result: not_found`, because the audit writer permits only the results `success`, `denied`, `invalid`, and `failure`. The query writes the entry before it sends the content. If the write fails, the operation gives 503 and no content.
