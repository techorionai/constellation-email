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

No operation returns 501. The service checks the token and the scope first. Then it checks the body and runs the operation. See the section "Messages".

## Roles

| Role | Permissions |
| ---- | ----------- |
| `sender` | `email:message:send`, `email:message:read`, `email:template:read` |
| `viewer` | `email:message:read`, `email:message:read_all`, `email:template:read`, `email:sender:read`, `email:suppression:read` |
| `admin` | All 9 permissions |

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

- A rule has an `app`, a `kind` (`domain` or `address`), and a `value`. The service changes the value to lower case before it checks and stores it.
- A rule of the kind `domain` has a domain with no `@`. A rule of the kind `address` has a full address. A value that does not agree with its kind gives 422 `validation_failed`.
- A domain must be in ASCII form. A Unicode domain gives 422 `validation_failed`. Send the IDNA ASCII form (`xn--`).
- A match is exact. The domain of `from` (the text after the last `@`) must equal the rule value, with no case. A subdomain and a suffix do not match: the rule `example.com` does not allow `a@mail.example.com` or `a@evilexample.com`.

## Suppressions

- A manual suppression has the reason `manual`. The address must be one plain address with no display name. The match of an address has no case, so `A@Example.com` and `a@example.com` are one address.
- `POST /v1/suppressions:lookup` finds one suppression by address. The address is in the body, because logs and traces keep a URL. A lookup is a read. It writes no audit entry.

## Messages

`Messages_send` accepts a message and puts it in a queue. The response is 202 with the `Message`. The status is `queued`, or `suppressed` if each recipient has a suppression. The service sends the message later. The caller reads the status with `Messages_get`.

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

The SMTP provider gives no delivery notification, so a message stays `sent` after the send (see [Providers](providers.md)).

### Who reads a message

- A caller with `email:message:read` reads the messages of the `app` claim of its token.
- A caller with no `app` claim and no `email:message:read_all` sees no message. A get gives 404 `message_not_found`, and a list gives an empty page.
- A caller with `email:message:read_all` (the roles `viewer` and `admin`) reads the messages of each app.
- A message of another app gives 404 `message_not_found`. A message has no subject, no text, no HTML, and no template variable in the response.
- The list filters are `status`, `createdFrom` (included), and `createdTo` (not included). A page token with other filters gives 400 `invalid_page_token`.
- The service deletes a message 24 hours after its send time. After that, a read gives 404.

## Paging

The 4 list operations use an opaque page token. The token has the operation, the filters, and the position. A token of more than 512 characters, a token that was changed, a token of another operation, and a token with other filters give 400 `invalid_page_token`. `pageSize` is 1 to 200. The default is 50.
