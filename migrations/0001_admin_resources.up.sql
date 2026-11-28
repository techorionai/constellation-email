CREATE TABLE templates (
    id          uuid        PRIMARY KEY,
    key         text        NOT NULL,
    description text        NULL,
    subject     text        NOT NULL,
    text_body   text        NULL,
    html_body   text        NULL,
    variables   jsonb       NOT NULL,
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL,
    CONSTRAINT templates_key_key UNIQUE (key)
);

CREATE INDEX templates_created_at_id_idx ON templates (created_at DESC, id DESC);

CREATE TABLE sender_rules (
    id         uuid        PRIMARY KEY,
    app        text        NOT NULL,
    kind       text        NOT NULL CHECK (kind IN ('domain', 'address')),
    value      text        NOT NULL,
    created_at timestamptz NOT NULL,
    CONSTRAINT sender_rules_app_kind_value_key UNIQUE (app, kind, value)
);

CREATE INDEX sender_rules_created_at_id_idx ON sender_rules (created_at DESC, id DESC);

CREATE TABLE suppressions (
    id            uuid        PRIMARY KEY,
    address       text        NOT NULL,
    address_lower text        NOT NULL,
    reason        text        NOT NULL CHECK (reason IN ('bounce', 'complaint', 'manual')),
    message_id    uuid        NULL,
    created_at    timestamptz NOT NULL,
    CONSTRAINT suppressions_address_lower_key UNIQUE (address_lower)
);

CREATE INDEX suppressions_created_at_id_idx ON suppressions (created_at DESC, id DESC);
