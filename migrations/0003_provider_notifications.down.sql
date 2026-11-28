UPDATE message_recipients SET state = 'sent' WHERE state IN ('delivered', 'bounced', 'complained');

ALTER TABLE message_recipients DROP CONSTRAINT message_recipients_state_check;
ALTER TABLE message_recipients ADD CONSTRAINT message_recipients_state_check
    CHECK (state IN ('pending', 'sent', 'failed', 'suppressed'));

DROP TABLE provider_notifications;
