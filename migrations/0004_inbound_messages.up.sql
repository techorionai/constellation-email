-- The inbound messages that a provider notice gives (decision D12). A row starts
-- as pending. The processor reads the content, parses it, and sets available. A
-- row that cannot be read gets the state failed. The migration adds a table only,
-- so the code of the previous version still works.
CREATE TABLE inbound_messages (
    id                  uuid        PRIMARY KEY,
    provider            text        NOT NULL,
    provider_message_id text        NOT NULL,
    notification_id     text        NOT NULL,
    state               text        NOT NULL CHECK (state IN ('pending', 'available', 'failed')),
    failure_code        text        NULL,
    attempts            integer     NOT NULL DEFAULT 0,
    next_attempt_at     timestamptz NOT NULL,
    received_at         timestamptz NOT NULL,
    content_ref         text        NULL,
    raw                 bytea       NULL,
    size_bytes          bigint      NOT NULL DEFAULT 0,
    recipients          jsonb       NOT NULL,
    verdicts            jsonb       NOT NULL,
    headers             jsonb       NULL,
    text_body           text        NULL,
    html_body           text        NULL,
    attachments         jsonb       NULL,
    available_at        timestamptz NULL,
    CONSTRAINT inbound_messages_provider_message_key UNIQUE (provider, provider_message_id)
);

CREATE INDEX inbound_messages_state_next_attempt_idx ON inbound_messages (state, next_attempt_at);
CREATE INDEX inbound_messages_received_at_id_idx ON inbound_messages (received_at, id);
