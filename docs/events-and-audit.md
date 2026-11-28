# Events and audit

## Events

The service registers 6 event types with the events service at start. They are the message events of the contract (`email.message.*`). The service writes them from the next issue. The admin resources (templates, sender rules, and suppressions) write no events.

The service is not ready until the registration is done.

## Audit

Each change of an admin resource writes one audit entry in the transaction of the change. The entry has the action, the target, and the result.

| Action | Target type | Details |
| ------ | ----------- | ------- |
| `email:template:create` | `template` | `key` |
| `email:template:update` | `template` | `templateId`, `changedFields` |
| `email:template:delete` | `template` | `templateId`, `key` |
| `email:sender_rule:create` | `sender_rule` | `ruleId`, `app`, `kind`, and `value` only for the kind `domain` |
| `email:sender_rule:delete` | `sender_rule` | `ruleId`, `app`, `kind`, and `value` only for the kind `domain` |
| `email:suppression:create` | `suppression` | `suppressionId`, `reason` |
| `email:suppression:delete` | `suppression` | `suppressionId`, `reason` |

The target ID is the UUID of the resource. The result is `success` for a change.

A request that is refused writes one more kind of entry:

- `denied`: the token has not the scope of a write operation.
- `invalid`: the request is not valid, for example a duplicate, a missing resource, or a body that fails the checks.

A `denied` or `invalid` entry has the action of the operation, the code of the reason, and the ID of the path. It has no field of the request body. The entry is written in a short transaction of its own. A limit for each principal (`EMAIL_AUDIT__REFUSED_LIMIT_PER_MINUTE`, default 60) drops the entries over the limit. The first dropped entry in a window gives a warn log record.

## No address in audit entries

An address is personal data, and the audit trail keeps entries for 7 days by default. No suppression entry has an address. A sender rule of the kind `address` has no `value` in the entry. A refused request has no field of the body. A read, including the lookup of a suppression, writes no entry.
