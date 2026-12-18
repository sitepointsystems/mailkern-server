-- Slice 8: feedback ingestion (docs/PLAN.md sections 3, 5, 6 and 9).
--
-- SES reports what happened to each message (delivery, bounce, complaint, delay, reject) through the SNS
-- topic of the tenant's connection, which posts to /v1/feedback/ses/{feedback_token}. Every verified SNS
-- message is kept in provider_raw_events exactly as received: the body is stored encrypted (it carries
-- recipient addresses), with the row's public id as context, so it decrypts byte for byte. The rows are
-- evidence: read, listed and replayed by operators, never edited or deleted by anyone (decision 11). Only
-- the processing outcome (state, note, processed_at, replays) moves. A redelivered SNS message finds its
-- row by checksum, so it is stored and applied once.
--
-- Tenant erasure cascades its raw events; erasing the connection detaches them (ses_connection_id NULL),
-- as section 5 says for messages.
CREATE TABLE IF NOT EXISTS provider_raw_events (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    ses_connection_id BIGINT UNSIGNED NULL,
    provider VARCHAR(16) NOT NULL DEFAULT 'ses',
    -- SHA-256 of the connection's public id and the SNS MessageId: one row per SNS message per connection.
    checksum CHAR(64) NOT NULL,
    sns_message_id VARCHAR(100) NOT NULL,
    sns_type VARCHAR(40) NOT NULL,
    topic_arn VARCHAR(256) NOT NULL,
    -- What the notification is about, read after the signature was verified, for lists and search.
    event_type VARCHAR(40) NULL,
    provider_message_id VARCHAR(255) NULL,
    payload_encrypted LONGTEXT NOT NULL,
    size_bytes INT UNSIGNED NOT NULL,
    state ENUM('received','processed','unmatched','ignored','failed') NOT NULL DEFAULT 'received',
    note VARCHAR(500) NULL,
    received_at DATETIME(3) NOT NULL,
    processed_at DATETIME(3) NULL,
    replays INT UNSIGNED NOT NULL DEFAULT 0,
    last_replayed_at DATETIME(3) NULL,
    UNIQUE KEY uq_provider_raw_events_public_id (public_id),
    UNIQUE KEY uq_provider_raw_events_checksum (checksum),
    KEY ix_provider_raw_events_list (public_id, state),
    KEY ix_provider_raw_events_tenant (tenant_id, public_id),
    KEY ix_provider_raw_events_provider_message (provider_message_id),
    CONSTRAINT fk_provider_raw_events_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_provider_raw_events_connection FOREIGN KEY (ses_connection_id) REFERENCES ses_connections (id) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- What SES reports after it accepted a message. The order of strength (Feedback\FeedbackProcessor::RANK)
-- decides which report a message shows; a weaker or older one never moves it back.
ALTER TABLE messages MODIFY COLUMN state ENUM('queued','preparing','sending','accepted','suppressed','rejected','failed','cancelled','delivered','delayed','soft_bounced','hard_bounced','complained') NOT NULL;

ALTER TABLE messages ADD COLUMN IF NOT EXISTS delivered_at DATETIME(3) NULL AFTER accepted_at;

-- Feedback finds its message by the id SES gave it.
ALTER TABLE messages ADD KEY IF NOT EXISTS ix_messages_provider_message (provider_message_id);

-- A provider event is recorded once: its dedupe key is derived from the event itself, so a redelivered or
-- replayed notification maps to the same key. The dispatcher's own events have none.
ALTER TABLE delivery_events ADD COLUMN IF NOT EXISTS dedupe_key CHAR(64) NULL AFTER type;

ALTER TABLE delivery_events ADD UNIQUE KEY IF NOT EXISTS uq_delivery_events_dedupe (dedupe_key);

-- The SNS subscription of the connection's topic to Mailkern's feedback endpoint: when it was asked for,
-- and when SNS's confirmation arrived and was confirmed.
ALTER TABLE ses_connections ADD COLUMN IF NOT EXISTS feedback_subscription_arn VARCHAR(256) NULL AFTER feedback_error;

ALTER TABLE ses_connections ADD COLUMN IF NOT EXISTS feedback_subscribed_at DATETIME(3) NULL AFTER feedback_subscription_arn;

ALTER TABLE ses_connections ADD COLUMN IF NOT EXISTS feedback_confirmed_at DATETIME(3) NULL AFTER feedback_subscribed_at;

-- Why the connection is paused when Mailkern paused it (Feedback\AnomalyGuard); NULL when a person did.
ALTER TABLE ses_connections ADD COLUMN IF NOT EXISTS paused_reason VARCHAR(500) NULL AFTER paused;
