CREATE TABLE messages (
    id                  uuid        PRIMARY KEY,
    sender_app          text        NOT NULL,
    state               text        NOT NULL CHECK (state IN ('queued', 'sending', 'sent', 'partially_sent', 'failed', 'suppressed')),
    from_address        text        NOT NULL,
    from_name           text        NULL,
    reply_to            text        NULL,
    subject             text        NOT NULL,
    text_body           text        NULL,
    html_body           text        NULL,
    template_key        text        NULL,
    in_reply_to         text        NULL,
    references_ids      text[]      NULL,
    attempts            integer     NOT NULL DEFAULT 0,
    send_at             timestamptz NOT NULL,
    next_attempt_at     timestamptz NOT NULL,
    sent_at             timestamptz NULL,
    failure_code        text        NULL,
    provider            text        NULL,
    provider_message_id text        NULL,
    message_id_header   text        NULL,
    created_at          timestamptz NOT NULL,
    updated_at          timestamptz NOT NULL
);

CREATE INDEX messages_state_next_attempt_idx ON messages (state, next_attempt_at);
CREATE INDEX messages_app_created_at_id_idx ON messages (sender_app, created_at DESC, id DESC);
CREATE INDEX messages_created_at_id_idx ON messages (created_at DESC, id DESC);
CREATE INDEX messages_provider_message_idx ON messages (provider, provider_message_id);
CREATE INDEX messages_send_at_idx ON messages (send_at);

CREATE TABLE message_recipients (
    message_id    uuid        NOT NULL REFERENCES messages (id) ON DELETE CASCADE,
    position      integer     NOT NULL,
    address       text        NOT NULL,
    address_lower text        NOT NULL,
    kind          text        NOT NULL CHECK (kind IN ('to', 'cc', 'bcc')),
    state         text        NOT NULL CHECK (state IN ('pending', 'sent', 'failed', 'suppressed')),
    bounce_type   text        NULL,
    updated_at    timestamptz NOT NULL,
    PRIMARY KEY (message_id, position)
);

CREATE INDEX message_recipients_address_lower_idx ON message_recipients (address_lower);

CREATE TABLE idempotency_keys (
    app          text        NOT NULL,
    key          text        NOT NULL,
    request_hash bytea       NOT NULL,
    message_id   uuid        NOT NULL,
    created_at   timestamptz NOT NULL,
    PRIMARY KEY (app, key)
);

CREATE INDEX idempotency_keys_created_at_idx ON idempotency_keys (created_at);

-- The retention job deletes the rows with a subquery on the key column
-- message_id. Without this index, each batch scans the table.
CREATE INDEX idempotency_keys_message_id_idx ON idempotency_keys (message_id);
