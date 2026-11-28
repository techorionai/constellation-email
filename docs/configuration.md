# Configuration

The service reads environment variables with the prefix `EMAIL_`. A double underscore (`__`) is a level of the config.

| Variable | Default | Rule |
| -------- | ------- | ---- |
| `EMAIL_LOG_LEVEL` | `info` | |
| `EMAIL_HTTP__ADDR` | `:8080` | The public server |
| `EMAIL_HTTP__TRUSTED_PROXIES` | empty | A comma list of CIDR prefixes. The default ignores `X-Forwarded-For` |
| `EMAIL_ADMIN__*` | `:9090` | The admin server (`health.Config`) |
| `EMAIL_DATABASE__*` | | PostgreSQL (`clients/postgres.Config`). `MAX_CONNS` must be 10 or more |
| `EMAIL_VALKEY__*` | | Valkey (`clients/valkey.Config`). Use the key prefix `email` |
| `EMAIL_AUTH__*` | | The JWT verifier (`auth/jwt.Config`). `ISSUER` is required |
| `EMAIL_AUTH__INTROSPECT__*` | cache `30s` | The verifier of personal API tokens. The cache time is 1 s to 60 s |
| `EMAIL_CLIENT__*` | | The client credentials of the service (`auth/clientcred.Config`) |
| `EMAIL_IDENTITY__*` | | The identity client (`clients/identity.Config`) |
| `EMAIL_EVENTS__*` | | The events client (`clients/events.Config`) |
| `EMAIL_AUDIT__REFUSED_LIMIT_PER_MINUTE` | `60` | 1 to 10000 |
| `EMAIL_RETENTION__{OUTBOX,EVENT_STREAM,AUDIT_OUTBOX,AUDIT_STREAM}__*` | `72h`, `72h`, `168h`, `168h` | `retention.Config` |

The provider option (`EMAIL_PROVIDER`) comes with the first provider adapter in the next issue.

## The audience

The code sets the audience `email` for the JWT verifier and for the introspection verifier. The variables `EMAIL_AUTH__AUDIENCE` and `EMAIL_AUTH__INTROSPECT__AUDIENCE` have no effect. A wrong value would let the tokens of another service in.

## Valkey

The Valkey user of the service needs the key pattern `~email:*`, the command rule of platform-go, the 2 stream selectors of the event producer, and the selector of the audit producer. The provisioner of `constellation-deploy` sets them. The app `email` must be in `audit.apps`.

## The client

The client `email` in the clients file of identity needs the role `events:producer`, so that the service can register its event types.
