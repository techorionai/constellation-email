# API

The contract is `api/openapi/Constellation.Email.openapi.yaml`. This page gives the rules that the service adds. All responses have `Cache-Control: no-store` and `Pragma: no-cache`, also the 404, 405, 413, and 500 responses.

## Operations and scopes

| Operation | Route | Scope |
| --------- | ----- | ----- |
| `Templates_list` | `GET /v1/templates` | `email:template:read` |
| `Templates_get` | `GET /v1/templates/{id}` | `email:template:read` |
| `Templates_create` | `POST /v1/templates` | `email:template:write` |
| `Templates_update` | `PATCH /v1/templates/{id}` | `email:template:write` |
| `Templates_delete` | `DELETE /v1/templates/{id}` | `email:template:write` |
| `SenderRules_list` | `GET /v1/sender-rules` | `email:sender:read` |
| `SenderRules_create` | `POST /v1/sender-rules` | `email:sender:write` |
| `SenderRules_delete` | `DELETE /v1/sender-rules/{id}` | `email:sender:write` |
| `Suppressions_list` | `GET /v1/suppressions` | `email:suppression:read` |
| `Suppressions_lookup` | `POST /v1/suppressions:lookup` | `email:suppression:read` |
| `Suppressions_create` | `POST /v1/suppressions` | `email:suppression:write` |
| `Suppressions_delete` | `DELETE /v1/suppressions/{id}` | `email:suppression:write` |
| `Messages_send` | `POST /v1/messages` | `email:message:send` |
| `Messages_list` | `GET /v1/messages` | `email:message:read` |
| `Messages_get` | `GET /v1/messages/{id}` | `email:message:read` |
| `InboundMessages_list` | `GET /v1/inbound-messages` | `email:inbound:read` |
| `InboundMessages_get` | `GET /v1/inbound-messages/{id}` | `email:inbound:read` |
| `InboundMessages_getRaw` | `GET /v1/inbound-messages/{id}/raw` | `email:inbound:read` |
| `InboundMessages_getAttachment` | `GET /v1/inbound-messages/{id}/attachments/{index}` | `email:inbound:read` |
| `ProviderNotifications_receive` | `POST /v1/provider-notifications/{provider}` | None. The provider has no token |

No operation returns 501. The service checks the token and the scope first. Then it checks the body and runs the operation. See the section "Messages".

## Provider notifications

The operation `ProviderNotifications_receive` is the endpoint that an email provider calls to report the delivery of a message. The client of this API does not call it. The path has the provider key of the configuration, for example `ses`. The body is the raw text of the notification, with the content type `text/plain`. The route has no bearer token, no scope check, and no `app` claim.

The service does the checks in this order, as the contract says:

1. The size of the body. A body of more than 512 KiB gives 413 `content_too_large`.
2. The rate limits. A source with more than 5 refused requests in the last 10 seconds gives 429 with `Retry-After: 10`. A provider key with more than 50 requests in one second gives 429 with `Retry-After: 1`.
3. The media type. A type that is not `text/plain` (parameters such as `charset` are permitted) gives 400 `invalid_notification`. More than 100 headers or more than 32 KiB of header data also give 400.
4. The provider key and the authenticity. A key that the configuration does not have gives the same 403 `notification_refused` as a request that fails the check. The problem does not say which check failed. The service writes a `warn` log record and counts the result `refused` with the provider key and a fixed reason code. A refused request counts for the limit of its source.
5. The decode. A request that is authentic and that the service cannot read gives 400 `invalid_notification`.

A valid notification, a duplicate, a notification for a message that the retention job deleted, and a kind that the service does not use all give 204. A store that is not available gives 503 with `Retry-After`. A store error gives 500.

The source of the limit is the client address. If `EMAIL_HTTP__TRUSTED_PROXIES` is empty, it is the remote address of the connection, and the service ignores `X-Forwarded-For`. If the remote address is in a prefix of the list, the service reads `X-Forwarded-For` from right to left. The client address is the first address that is not in the list. If a value is not an IP address, the client address is the last trusted address. Behind a reverse proxy, set the list. Without it, all requests of the proxy have one address, and 6 refused requests would block all notifications.

## Roles

| Role | Permissions |
| ---- | ----------- |
| `sender` | `email:message:send`, `email:message:read`, `email:template:read` |
| `viewer` | `email:message:read`, `email:message:read_all`, `email:template:read`, `email:sender:read`, `email:suppression:read` |
| `inbound_reader` | `email:inbound:read` |
| `admin` | All 10 permissions |

The permission `email:message:read_all` lets a caller read the messages of all apps. The roles `viewer` and `admin` have it. The role `sender` does not.

## Errors

| Status | Code | Case |
| ------ | ---- | ---- |
| 400 | `invalid_request` | The body cannot be read. A send has both `template` and `content`, or neither. A list of recipients has more than 50 addresses. The `Idempotency-Key` is not valid. The address of a lookup is not valid |
| 400 | `invalid_parameter` | `pageSize` is not from 1 to 200, or `reason` is not a reason |
| 400 | `invalid_page_token` | The page token is not valid |
| 400 | `empty_update` | The update has no field |
| 401 | | The token is missing or not valid |
| 403 | | The token has not the scope |
| 404 | `template_not_found`, `sender_rule_not_found`, `suppression_not_found`, `message_not_found` | The resource does not exist. A message of another app gives `message_not_found` |
| 409 | `template_key_taken`, `sender_rule_exists`, `suppression_exists` | The resource exists |
| 409 | `idempotency_request_in_progress` | A request with the same `Idempotency-Key` did not finish. The response has `Retry-After: 1` |
| 413 | `content_too_large` | The body is larger than 2 MiB (16 MiB for the template create and update operations). A send also gives 413 if the built message, with the encoding and the headers, is larger than the limit of the provider (`MaxMessageBytes`) |
| 422 | `validation_failed` | A field fails a check. The `errors` list names each field |
| 422 | `sender_not_allowed` | The caller has no `app` claim, or no sender rule of its app allows `from` |
| 422 | `template_not_found` | A template send names a key that does not exist |
| 422 | `template_variables_invalid` | A required variable is missing, a variable is not in the template, or a part of the render is over its limit. The `errors` list names the variable or the part |
| 422 | `idempotency_key_reused` | The `Idempotency-Key` was used with another body |
| 422 | `template_syntax_invalid` | The template has a syntax error, a variable that is not in the list, or an action that is not permitted |
| 429 | | Reserved. The service has no rate limiter, so no operation returns 429 |
| 503 | `unavailable` | PostgreSQL is not available. The response has `Retry-After: 5` |
| 503 | `service_unavailable` | A template create or update request waited for a free slot until its context ended. The server reads at most 4 of these requests at the same time. The response has `Retry-After: 1` |

## Templates

- The subject and the text use `text/template` syntax. The HTML uses `html/template` syntax, which escapes each value for HTML. The option `missingkey=error` is on.
- The functions are `and`, `or`, `not`, `eq`, `ne`, `lt`, `le`, `gt`, `ge`, `len`, `html`, `js`, and `urlquery`. The functions `printf`, `print`, `println`, `index`, `slice`, and `call` are not permitted. The actions `range`, `define`, `template`, and `block` are not permitted.
- A variable in a template must be in the `variables` list. A variable name matches `^[A-Za-z][A-Za-z0-9_]{0,63}$`. A template has a maximum of 50 variables.
- The key matches `^[a-z][a-z0-9_.-]{0,63}$`. The `description` has a maximum of 500 characters. The `text` and the `html` have 1 to 1048576 bytes. On create, an empty `html` is an error.
- A PATCH with `html` set to an empty string deletes the HTML part. A PATCH with `text` set to an empty string gives 422 `validation_failed`. An empty `description` removes the description.
- A delete of a template does not change a message in the queue, because a message keeps its rendered content.

### Header values

The subject has 1 to 998 characters and no control character (U+0000 to U+001F and U+007F). This includes CR, LF, and tab. The rule applies to the subject source of a template and to the subject that a render gives. One function, `domain.CheckHeaderValue`, does the check. A send uses it for each header value: `fromName`, `from`, each address, the subject, `inReplyTo`, and each item of `references`. A value with CR, LF, or another control character gives 422 `validation_failed`.

### Render limits

A render writes each part into a writer with a limit: 998 characters for the subject, and 1 MiB for the text and for the HTML. At the limit, the render stops with `template_variables_invalid` that names the part. An optional variable that a send does not give is an empty string.

## Sender rules

- An operator can also manage rules with the `sender-rules` subcommands of the binary. See `docs/operations.md`. Their audit entries have the actor `operator` and `details.origin` `cli`.

- A rule has an `app`, a `kind` (`domain` or `address`), and a `value`. The service changes the value to lower case before it checks and stores it.
- A rule of the kind `domain` has a domain with no `@`. A rule of the kind `address` has a full address. A value that does not agree with its kind gives 422 `validation_failed`.
- A domain must be in ASCII form. A Unicode domain gives 422 `validation_failed`. Send the IDNA ASCII form (`xn--`).
- A match is exact. The domain of `from` (the text after the last `@`) must equal the rule value, with no case. A subdomain and a suffix do not match: the rule `example.com` does not allow `a@mail.example.com` or `a@evilexample.com`.

## Suppressions

- A manual suppression has the reason `manual`. The address must be one plain address with no display name. The match of an address has no case, so `A@Example.com` and `a@example.com` are one address.
- `POST /v1/suppressions:lookup` finds one suppression by address. The address is in the body, because logs and traces keep a URL. A lookup is a read. It writes no audit entry.

## Messages

`Messages_send` accepts a message and puts it in a queue. The response is 202 with the `Message`. The status is `queued`, or `suppressed` if each recipient has a suppression. The service sends the message later. The caller reads the status with `Messages_get`.

The `Message` has the field `messageIdHeader`. Its value is the `Message-ID` header that the provider sent. The field is present after the provider accepted the message, at the same time as `sentAt`. Before that, and for a message that no provider accepted, the field is absent. A caller uses the value for threading. The field is in the responses of `Messages_send` (also a replay), `Messages_get`, and `Messages_list`.

### The send request

- The body has `template` or `content`. A body with both, or with neither, gives 400 `invalid_request`. A list `to`, `cc`, or `bcc` of more than 50 addresses also gives 400, because the schema of the contract has this limit.
- The total of `to`, `cc`, and `bcc` is a maximum of 50 addresses. The service checks the total and gives 422 `validation_failed`.
- A template send has a maximum of 50 variables. A variable name matches `^[A-Za-z][A-Za-z0-9_]{0,63}$`. A value has a maximum of 10000 characters. `references` has a maximum of 100 items. `inReplyTo` and each item of `references` is one message ID with 1 to 997 octets, no space, and no control character.
- The service writes each header line with the folding of RFC 5322. A line has 78 octets or less where a space allows it, and never more than 998 octets. A value that cannot go in a header line of 998 octets or less, for example a subject of 998 characters with no space, gives 422 `validation_failed`.
- `sendAt` is the send time. A time in the past, or no time, means now. A time more than 7 days after the request gives 422 `validation_failed`.
- The caller must have an `app` claim. A sender rule of that app must allow `from`. Otherwise the answer is 422 `sender_not_allowed`. The answer is the same for the two cases. The match uses the ASCII case rule only, so a domain with a non-ASCII letter does not match the rule of an ASCII domain. The worker checks the rules again when it sends. If an admin deleted the rule while the message waited in the queue (for example a message with `sendAt`), the message fails with `permanent_rejection` and the provider gets nothing.
- The service renders a template when it accepts the message, and it keeps the rendered subject and bodies. A later change of the template does not change the message.
- A recipient that has a suppression gets the state `suppressed`, and the service does not send to it. The check is done at the send request and again when the worker sends.

### Idempotency

The header `Idempotency-Key` is optional (1 to 255 printable ASCII characters). The service keeps a key for each app for 24 hours.

| Case | Answer |
| ---- | ------ |
| The key is new | 202 |
| The same key with the same body | 202 with the first message. The service makes no second message |
| The same key with another body | 422 `idempotency_key_reused` |
| The first request with the key did not finish in 1 second | 409 `idempotency_request_in_progress` with `Retry-After: 1` |

The service reads the key before all other checks. A retry of an accepted request gets the first message, also if a sender rule, a template, or a suppression changed after the first request. Two bodies are the same if their JSON data is the same. The order of the keys and the white space do not matter.

### Statuses

| Status | Meaning |
| ------ | ------- |
| `queued` | The service waits to send, or waits for a retry |
| `sending` | A worker has the message |
| `sent` | The provider accepted the message for each recipient that is not suppressed |
| `partially_sent` | The provider accepted the message for some recipients and rejected the others |
| `failed` | The provider accepted no recipient. `failureCode` is `permanent_rejection`, `attempts_exhausted`, or `expired` |
| `suppressed` | Each recipient has a suppression |

A message stays `sent` or `partially_sent` after the send. A delivery notification changes only the status of a recipient. The recipient statuses are `pending`, `sent`, `delivered`, `bounced`, `complained`, `suppressed`, and `failed`. A recipient only moves to a stronger status: `sent`, then `delivered`, then `bounced`, then `complained`. A `delivered` notification does not replace `bounced` or `complained`, and a `bounced` notification does not replace `complained`. A recipient with the status `bounced` has a `bounceType`. The SMTP provider gives no delivery notification, so its recipients stay `sent` (see [Providers](providers.md)).

### Who reads a message

- A caller with `email:message:read` reads the messages of the `app` claim of its token.
- A caller with no `app` claim and no `email:message:read_all` sees no message. A get gives 404 `message_not_found`, and a list gives an empty page.
- A caller with `email:message:read_all` (the roles `viewer` and `admin`) reads the messages of each app.
- A message of another app gives 404 `message_not_found`. A message has no subject, no text, no HTML, and no template variable in the response.
- The list filters are `status`, `createdFrom` (included), and `createdTo` (not included). A page token with other filters gives 400 `invalid_page_token`.
- The service deletes a message 24 hours after its send time. After that, a read gives 404.

## Paging

The 4 list operations use an opaque page token. The token has the operation, the filters, and the position. A token of more than 512 characters, a token that was changed, a token of another operation, and a token with other filters give 400 `invalid_page_token`. `pageSize` is 1 to 200. The default is 50.

## Inbound messages

The scope `email:inbound:read` gives access to the inbound mail of all senders. The role `inbound_reader` has this scope. The role `admin` has it too. A principal with the scope reads all inbound messages. The messages have no app.

- Only a message with the state `available` is visible. `list` does not show a message that is `pending` or `failed`. `get`, `getRaw`, and `getAttachment` give 404 `inbound_message_not_found` for such a message.
- `list` has the filters `receivedFrom` (included) and `receivedTo` (not included). A `receivedFrom` that is not before `receivedTo` gives 400 `invalid_parameter`. The order is `receivedAt` descending, then `id` descending. A page token of another operation, or with other filters, gives 400 `invalid_page_token`.
- `get` gives `text` and `html` as UTF-8. Each part has a maximum of 2 MiB. If the service cut a part, `textTruncated` or `htmlTruncated` is true, and the full part is in the raw message. `html` is content from an unknown sender. A consumer must sanitize it before it shows it. `from` is a list of mailboxes. It is empty if the message has no valid `From` mailbox. The service drops a mailbox with an address that has a control character, a format character (for example U+202E), a line or paragraph separator, or a space. It parses each address of a header on its own, so one bad address does not delete the other addresses. A consumer must not trust `from` if `verdicts.dmarc` is not `pass`.
- The download operations send `Cache-Control: no-store`, `Pragma: no-cache`, `X-Content-Type-Options: nosniff`, and `Content-Disposition: attachment`. `getRaw` has the type `message/rfc822` and the file name `<id>.eml`. `getAttachment` has the type `application/octet-stream` and the RFC 8187 form `filename*=UTF-8''<percent-encoded name>`. The declared type of the sender is only in `InboundAttachment.contentType`.
- The file name of an attachment has the safe form. The service deletes all text up to the last slash or backslash, each control character, format character, line separator, and paragraph separator, and each of the characters `"`, `:`, `<`, `>`, `|`, `?`, and `*` (they have a meaning in a Windows path). It removes leading dots and trailing dots and spaces. The name is `attachment-<index>` if no text remains, if the name is only dots, or if the base name is a reserved device name (for example `CON`, `NUL`, or `COM1`). `get` and the header of `getAttachment` have the same name. A part with no file name has no `filename` in `get`.
- An attachment index from 0 to 199 that the message does not have gives 404 `attachment_not_found`. An index out of this range gives 400 `invalid_parameter`. The service parses the raw message again for each `getAttachment` call. `EMAIL_INBOUND__ATTACHMENT_CONCURRENCY` limits the reads at the same time. `getAttachment` and `getRaw` take a slot before they read the raw bytes, and a request waits for a slot until its context ends (then 503 `unavailable`). A body with a base64 or quoted-printable encoding that is not valid gives the size of the decoded bytes in `get`, and `getAttachment` gives 500 and no partial bytes. A `getAttachment` call for a missing attachment writes the audit result `not_found`.
- The virus verdict: if `verdicts.virus` is not `pass`, the consumer treats the content as not scanned. The values `gray`, `none`, and `unavailable` mean that no scan result is available. A consumer must not offer an attachment download and must not render links or images with no warning. The service gives no event and no read for a message with the virus verdict `fail`.
- Each read operation writes one audit entry (see [Events and audit](events-and-audit.md)). If the entry cannot be written, the operation gives 503 `unavailable` and no content.
