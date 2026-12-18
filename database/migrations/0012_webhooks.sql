-- Slice 9: webhook endpoints and deliveries (docs/PLAN.md sections 3, 5, 6 and 9), from HeySender's migrations
-- 0001 (outbox_events) and 0003 (webhook_endpoints, webhook_deliveries), with tenant_id for HeySender's
-- account and workspace.
--
-- outbox_events: what happened to a message, written in the same transaction as its delivery event and fanned
-- out afterwards (Shared\Outbox\OutboxDispatcher) to the tenant's webhook endpoints. The payload names the
-- message and the event; the recipient's address is read from the message when the delivery is built, so it
-- is not kept here. Dispatched rows are pruned after seven days.
CREATE TABLE IF NOT EXISTS outbox_events (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    event_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    -- The message the event is about: erasing it erases its events (section 5).
    message_id BIGINT UNSIGNED NULL,
    event_type VARCHAR(60) NOT NULL,
    aggregate_type VARCHAR(40) NOT NULL,
    aggregate_id VARCHAR(40) NOT NULL,
    payload TEXT NOT NULL,
    state ENUM('pending','dispatched','failed') NOT NULL DEFAULT 'pending',
    attempts INT UNSIGNED NOT NULL DEFAULT 0,
    next_attempt_at DATETIME(3) NOT NULL,
    dispatched_at DATETIME(3) NULL,
    last_error TEXT NULL,
    created_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_outbox_events_event_id (event_id),
    KEY ix_outbox_events_due (state, next_attempt_at),
    KEY ix_outbox_events_tenant (tenant_id, created_at),
    CONSTRAINT fk_outbox_events_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_outbox_events_message FOREIGN KEY (message_id) REFERENCES messages (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- A tenant's webhook endpoint (R8), with the resource contract's common columns. The signing secret is stored
-- encrypted (Shared\Crypto\Encryptor, the endpoint's public id as context) and shown once, at create and at
-- rotation; the previous secret keeps signing for a day after a rotation. state is the delivery state:
-- active, paused (by a person) or disabled (by Mailkern, after a failure streak). Soft delete pauses the
-- endpoint's pending deliveries; restore resumes them; hard delete cascades them.
CREATE TABLE IF NOT EXISTS webhook_endpoints (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    url VARCHAR(2000) NOT NULL,
    description VARCHAR(255) NOT NULL DEFAULT '',
    event_types TEXT NOT NULL,
    secret_current_encrypted TEXT NOT NULL,
    secret_previous_encrypted TEXT NULL,
    secret_rotated_at DATETIME(3) NULL,
    state ENUM('active','paused','disabled') NOT NULL DEFAULT 'active',
    disabled_reason VARCHAR(255) NULL,
    failure_streak INT UNSIGNED NOT NULL DEFAULT 0,
    failing_since DATETIME(3) NULL,
    last_success_at DATETIME(3) NULL,
    last_failure_at DATETIME(3) NULL,
    version INT UNSIGNED NOT NULL DEFAULT 1,
    created_at DATETIME(3) NOT NULL,
    created_by_type VARCHAR(16) NOT NULL,
    created_by_id BIGINT UNSIGNED NULL,
    created_by_label VARCHAR(254) NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    deleted_at DATETIME(3) NULL,
    deleted_by_type VARCHAR(16) NULL,
    deleted_by_id BIGINT UNSIGNED NULL,
    deleted_by_label VARCHAR(254) NULL,
    UNIQUE KEY uq_webhook_endpoints_public_id (public_id),
    KEY ix_webhook_endpoints_list (tenant_id, deleted_at, public_id),
    CONSTRAINT fk_webhook_endpoints_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- One event delivered to one endpoint (R8a): the signed body (encrypted: it carries the recipient's address,
-- with the delivery's public id as context), the attempts made, the last answer and when the next attempt is
-- due. Append-only: nobody edits or deletes a delivery; only its outcome moves while it is pending. Redeliver
-- adds a new delivery of the same event (redelivery_of), so the first one stays as it ended.
--
-- One original delivery per endpoint and event (original_key is NULL for redeliveries), so a redispatched
-- outbox event creates nothing twice.
CREATE TABLE IF NOT EXISTS webhook_deliveries (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    endpoint_id BIGINT UNSIGNED NOT NULL,
    -- The message the event is about (NULL for a test event): erasing it erases its deliveries.
    message_id BIGINT UNSIGNED NULL,
    event_id VARCHAR(40) NOT NULL,
    event_type VARCHAR(60) NOT NULL,
    redelivery_of VARCHAR(40) NULL,
    original_key VARCHAR(40) AS (IF(redelivery_of IS NULL, event_id, NULL)) PERSISTENT,
    attempt SMALLINT UNSIGNED NOT NULL DEFAULT 0,
    state ENUM('pending','succeeded','exhausted') NOT NULL DEFAULT 'pending',
    request_body_encrypted MEDIUMTEXT NOT NULL,
    response_status SMALLINT UNSIGNED NULL,
    response_excerpt VARCHAR(1000) NULL,
    latency_ms INT UNSIGNED NULL,
    error VARCHAR(500) NULL,
    -- Every attempt as it ended: [{attempt, at, status, latency_ms, error}].
    attempts_log TEXT NULL,
    next_attempt_at DATETIME(3) NOT NULL,
    delivered_at DATETIME(3) NULL,
    created_at DATETIME(3) NOT NULL,
    created_by_label VARCHAR(254) NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_webhook_deliveries_public_id (public_id),
    UNIQUE KEY uq_webhook_deliveries_original (endpoint_id, original_key),
    KEY ix_webhook_deliveries_due (state, next_attempt_at),
    KEY ix_webhook_deliveries_list (tenant_id, endpoint_id, public_id),
    KEY ix_webhook_deliveries_message (message_id),
    CONSTRAINT fk_webhook_deliveries_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_webhook_deliveries_endpoint FOREIGN KEY (endpoint_id) REFERENCES webhook_endpoints (id) ON DELETE CASCADE,
    CONSTRAINT fk_webhook_deliveries_message FOREIGN KEY (message_id) REFERENCES messages (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
