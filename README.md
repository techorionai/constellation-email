# constellation-email

The email service of the Constellation platform. It keeps the templates, the sender rules, and the suppressions for outbound email. It publishes its permission manifest to the identity service, and it registers its event types with the events service at start. It writes an audit entry for each change and for each refused change through the audit outbox.

This version has the admin resources (templates, sender rules, and suppressions) and the outbound send path. A caller sends a message with `POST /v1/messages`. The service keeps it in PostgreSQL, puts it in a Valkey queue, and sends it with the provider that `EMAIL_PROVIDER` selects. The SMTP provider is the first one. The SES provider comes in a later issue.

The domain, the ports, and the application layer do not import a mail provider. A provider is an adapter behind the ports. See [Architecture](docs/architecture.md).

## Docs

- [Architecture](docs/architecture.md)
- [Configuration](docs/configuration.md)
- [API](docs/api.md)
- [Providers](docs/providers.md)
- [Operations](docs/operations.md)
- [Events and audit](docs/events-and-audit.md)
- [Retention](docs/retention.md)
- [Development](docs/development.md)

## Quick start

```sh
go test ./...
go test -tags=integration -timeout 40m ./...
docker build -t constellation-email .
```

Add `-race` to the test commands where the machine has a C compiler. The CI runs them with `-race`.

The API contract is in `constellation-contracts`. This repository has a copy of the OpenAPI file, of the permission manifest, and of the event type file in `api/openapi/`. The file `api/openapi/CONTRACTS_VERSION` gives the release tag of the copy.

## License

MIT. See `LICENSE`.
