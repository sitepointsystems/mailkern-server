-- Slice 7: messages and the ledger (docs/PLAN.md sections 6 and 9).
--
-- One submission (POST …/messages or …/messages/mime) stores its final MIME once, in message_bodies, and one
-- messages row per recipient. The body and the recipient's address are never stored in clear: both are
-- encrypted (Shared\Crypto\Encryptor) with their row's public id sealed in as context; to_email_hash (a
-- keyed HMAC of the canonical address, Shared\Crypto\LookupHasher) finds a recipient and checks suppression.
--
-- delivery_attempts (each provider call) and delivery_events (what happened to the message) are append-only
-- evidence: read and listed with their message, never edited, gone only with it.
--
-- usage_daily counts per tenant, day and metric; usage_subjects makes counting idempotent per subject (a
-- message is counted once, however often it is retried or reconciled).
CREATE TABLE IF NOT EXISTS message_bodies (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    -- The caller's Idempotency-Key header: the same key returns the same submission.
    idempotency_key VARCHAR(255) NULL,
    -- SHA-256 of the validated request, so a reused key with a different request is refused.
    request_hash VARCHAR(64) NOT NULL,
    -- LONGTEXT: up to 10 MB of MIME, as base64 inside the envelope.
    mime_encrypted LONGTEXT NOT NULL,
    size_bytes INT UNSIGNED NOT NULL,
    message_id_header VARCHAR(255) NOT NULL,
    created_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_message_bodies_public_id (public_id),
    UNIQUE KEY uq_message_bodies_idempotency (tenant_id, idempotency_key),
    CONSTRAINT fk_message_bodies_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS messages (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    -- CASCADE, though a body is only ever deleted once no message uses it: it lets the tenant's cascade
    -- remove bodies and messages in either order.
    body_id BIGINT UNSIGNED NOT NULL,
    -- Detach rules: erasing the domain or the connection keeps the message, with its from address.
    sending_domain_id BIGINT UNSIGNED NULL,
    ses_connection_id BIGINT UNSIGNED NULL,
    from_email VARCHAR(320) NOT NULL,
    to_email_encrypted TEXT NOT NULL,
    to_email_hash VARCHAR(64) NOT NULL,
    subject VARCHAR(998) NOT NULL DEFAULT '',
    tags TEXT NULL,
    state ENUM('queued','preparing','sending','accepted','suppressed','rejected','failed','cancelled') NOT NULL,
    -- Why the message was not sent (suppressed:…, cancelled, provider_…), machine-readable.
    reason VARCHAR(80) NULL,
    last_error VARCHAR(1000) NULL,
    attempts SMALLINT UNSIGNED NOT NULL DEFAULT 0,
    provider_message_id VARCHAR(255) NULL,
    scheduled_at DATETIME(3) NULL,
    lease_owner VARCHAR(80) NULL,
    lease_until DATETIME(3) NULL,
    accepted_at DATETIME(3) NULL,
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
    UNIQUE KEY uq_messages_public_id (public_id),
    KEY ix_messages_list (tenant_id, deleted_at, public_id),
    KEY ix_messages_to (tenant_id, to_email_hash),
    KEY ix_messages_body (body_id),
    KEY ix_messages_lease (state, lease_until),
    KEY ix_messages_domain (sending_domain_id, state),
    KEY ix_messages_connection (ses_connection_id),
    CONSTRAINT fk_messages_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_messages_body FOREIGN KEY (body_id) REFERENCES message_bodies (id) ON DELETE CASCADE,
    CONSTRAINT fk_messages_domain FOREIGN KEY (sending_domain_id) REFERENCES sending_domains (id) ON DELETE SET NULL,
    CONSTRAINT fk_messages_connection FOREIGN KEY (ses_connection_id) REFERENCES ses_connections (id) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS delivery_attempts (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    tenant_id BIGINT UNSIGNED NOT NULL,
    message_id BIGINT UNSIGNED NOT NULL,
    attempt SMALLINT UNSIGNED NOT NULL,
    worker VARCHAR(80) NOT NULL,
    state ENUM('in_flight','accepted','failed','rejected','unknown') NOT NULL,
    provider_message_id VARCHAR(255) NULL,
    error_category VARCHAR(40) NULL,
    diagnostic VARCHAR(1000) NULL,
    request_id VARCHAR(255) NULL,
    started_at DATETIME(3) NOT NULL,
    finished_at DATETIME(3) NULL,
    UNIQUE KEY uq_delivery_attempts (message_id, attempt),
    CONSTRAINT fk_delivery_attempts_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_delivery_attempts_message FOREIGN KEY (message_id) REFERENCES messages (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS delivery_events (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    tenant_id BIGINT UNSIGNED NOT NULL,
    message_id BIGINT UNSIGNED NOT NULL,
    type VARCHAR(40) NOT NULL,
    detail TEXT NULL,
    occurred_at DATETIME(3) NOT NULL,
    KEY ix_delivery_events_message (message_id, occurred_at, id),
    CONSTRAINT fk_delivery_events_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_delivery_events_message FOREIGN KEY (message_id) REFERENCES messages (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS usage_daily (
    tenant_id BIGINT UNSIGNED NOT NULL,
    day DATE NOT NULL,
    metric VARCHAR(40) NOT NULL,
    count BIGINT UNSIGNED NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, day, metric),
    CONSTRAINT fk_usage_daily_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS usage_subjects (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    tenant_id BIGINT UNSIGNED NOT NULL,
    metric VARCHAR(40) NOT NULL,
    subject_type VARCHAR(40) NOT NULL,
    subject_id VARCHAR(40) NOT NULL,
    day DATE NOT NULL,
    quantity INT UNSIGNED NOT NULL,
    created_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_usage_subjects (tenant_id, metric, subject_type, subject_id),
    CONSTRAINT fk_usage_subjects_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
