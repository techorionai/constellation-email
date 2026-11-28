-- The IDs of the notifications that a provider sent. The service ignores a
-- second notification with the same ID (decision D10).
CREATE TABLE provider_notifications (
    provider        text        NOT NULL,
    notification_id text        NOT NULL,
    received_at     timestamptz NOT NULL,
    PRIMARY KEY (provider, notification_id)
);

CREATE INDEX provider_notifications_received_at_idx ON provider_notifications (received_at);

-- A delivery notification sets the states delivered, bounced, and complained of
-- a recipient. The new check permits all old values, so the code of the previous
-- version still works.
ALTER TABLE message_recipients DROP CONSTRAINT message_recipients_state_check;
ALTER TABLE message_recipients ADD CONSTRAINT message_recipients_state_check
    CHECK (state IN ('pending', 'sent', 'failed', 'suppressed', 'delivered', 'bounced', 'complained'));
