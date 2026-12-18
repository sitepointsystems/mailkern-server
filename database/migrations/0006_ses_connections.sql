-- Slice 4: SES connections. A tenant's Amazon SES account, reached with an access key the tenant made in
-- its own AWS account. The secret access key is stored only encrypted (src/Shared/Crypto/Encryptor.php,
-- master key derived from APP_KEY, the connection's public id as context), never in plain text and never
-- in a response, log line or audit event. The state is derived by SesConnectionService from the last
-- check (src/SesConnections/ConnectionState.php). One live connection per tenant and name: live_name is
-- NULL once the row is soft-deleted, so the unique key holds only among live rows. Erasing the tenant
-- erases its connections and their quota samples (delete rules, docs/PLAN.md section 5).
CREATE TABLE IF NOT EXISTS ses_connections (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    name VARCHAR(120) NOT NULL,
    live_name VARCHAR(120) AS (IF(deleted_at IS NULL, name, NULL)) PERSISTENT,
    region VARCHAR(32) NOT NULL,
    access_key_id VARCHAR(128) NULL,
    secret_access_key_encrypted TEXT NULL,
    aws_account_id VARCHAR(12) NULL,
    paused TINYINT(1) NOT NULL DEFAULT 0,
    state ENUM('pending_credentials','credentials_invalid','feedback_pending','sandbox','ready','degraded','paused') NOT NULL DEFAULT 'pending_credentials',
    state_reason VARCHAR(500) NOT NULL,
    configuration_set VARCHAR(64) NOT NULL,
    sns_topic_arn VARCHAR(256) NULL,
    feedback_token CHAR(40) NOT NULL,
    feedback_configured_at DATETIME(3) NULL,
    feedback_error VARCHAR(500) NULL,
    key_verified_at DATETIME(3) NULL,
    key_error VARCHAR(500) NULL,
    sandbox TINYINT(1) NULL,
    sending_enabled TINYINT(1) NULL,
    max_24h_send INT UNSIGNED NULL,
    max_send_rate DECIMAL(10,2) NULL,
    sent_last_24h INT UNSIGNED NULL,
    last_checked_at DATETIME(3) NULL,
    last_error VARCHAR(1000) NULL,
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
    UNIQUE KEY uq_ses_connections_public_id (public_id),
    UNIQUE KEY uq_ses_connections_feedback_token (feedback_token),
    UNIQUE KEY uq_ses_connections_live_name (tenant_id, live_name),
    KEY ix_ses_connections_list (tenant_id, deleted_at, public_id),
    KEY ix_ses_connections_due (deleted_at, paused, last_checked_at),
    CONSTRAINT fk_ses_connections_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- What each check read from SES: quota, rate and sandbox, over time. Append-only; it goes with its
-- connection. tenant_id is kept so every tenant's data can be found and erased by tenant.
CREATE TABLE IF NOT EXISTS ses_quota_samples (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    tenant_id BIGINT UNSIGNED NOT NULL,
    ses_connection_id BIGINT UNSIGNED NOT NULL,
    sampled_at DATETIME(3) NOT NULL,
    sandbox TINYINT(1) NOT NULL,
    sending_enabled TINYINT(1) NOT NULL,
    max_24h_send INT UNSIGNED NULL,
    max_send_rate DECIMAL(10,2) NULL,
    sent_last_24h INT UNSIGNED NULL,
    KEY ix_ses_quota_samples_connection (ses_connection_id, sampled_at),
    CONSTRAINT fk_ses_quota_samples_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_ses_quota_samples_connection FOREIGN KEY (ses_connection_id) REFERENCES ses_connections (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
