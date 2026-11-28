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

The three message operations return 501 `not_implemented` in this version. The 501 response is not in the contract. It is a temporary response, and the next issue (techorionai/constellation-email#2) deletes it before the first release. `Messages_send` first checks the token, the scope, and the body. A body that matches neither branch of the send request gives 400 `invalid_request`.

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
| 400 | `invalid_request` | The body cannot be read, or the address of a lookup is not valid |
| 400 | `invalid_parameter` | `pageSize` is not from 1 to 200, or `reason` is not a reason |
| 400 | `invalid_page_token` | The page token is not valid |
| 400 | `empty_update` | The update has no field |
| 401 | | The token is missing or not valid |
| 403 | | The token has not the scope |
| 404 | `template_not_found`, `sender_rule_not_found`, `suppression_not_found` | The resource does not exist |
| 409 | `template_key_taken`, `sender_rule_exists`, `suppression_exists` | The resource exists |
| 413 | `content_too_large` | The body is larger than 2 MiB (8 MiB for the template operations) |
| 422 | `validation_failed` | A field fails a check. The `errors` list names each field |
| 422 | `template_syntax_invalid` | The template has a syntax error, a variable that is not in the list, or an action that is not permitted |
| 429 | | Reserved. The service has no rate limiter, so no operation returns 429 |
| 503 | `unavailable` | PostgreSQL is not available. The response has `Retry-After: 5` |

## Templates

- The subject and the text use `text/template` syntax. The HTML uses `html/template` syntax, which escapes each value for HTML. The option `missingkey=error` is on.
- The functions are `and`, `or`, `not`, `eq`, `ne`, `lt`, `le`, `gt`, `ge`, `len`, `html`, `js`, and `urlquery`. The functions `printf`, `print`, `println`, `index`, `slice`, and `call` are not permitted. The actions `range`, `define`, `template`, and `block` are not permitted.
- A variable in a template must be in the `variables` list. A variable name matches `^[A-Za-z][A-Za-z0-9_]{0,63}$`. A template has a maximum of 50 variables.
- The key matches `^[a-z][a-z0-9_.-]{0,63}$`. The `description` has a maximum of 500 characters. The `text` and the `html` have 1 to 1048576 bytes. On create, an empty `html` is an error.
- A PATCH with `html` set to an empty string deletes the HTML part. A PATCH with `text` set to an empty string gives 422 `validation_failed`. An empty `description` removes the description.
- A delete of a template does not change a message in the queue, because a message keeps its rendered content.

### Header values

The subject has 1 to 998 characters and no control character (U+0000 to U+001F and U+007F). This includes CR, LF, and tab. The rule applies to the subject source of a template and to the subject that a render gives. One function, `domain.CheckHeaderValue`, does the check. The next issue uses it for each header value of a send.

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

## Paging

The 3 list operations use an opaque page token. The token has the operation, the filters, and the position. A token of more than 512 characters, a token that was changed, a token of another operation, and a token with other filters give 400 `invalid_page_token`. `pageSize` is 1 to 200. The default is 50.
