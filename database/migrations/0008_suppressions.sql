-- Slice 6: suppressions. An address of a tenant that must not receive mail, with why (reason), how it got
-- here (source) and a note. The address is stored twice, never in clear: email_hash is a keyed HMAC of the
-- canonical address (Shared\Crypto\LookupHasher, key derived from APP_KEY), for exact lookups and the live
-- unique key; email_encrypted is the address encrypted for display (Shared\Crypto\Encryptor), with the
-- row's public id sealed in as context, so a ciphertext copied onto another row does not decrypt.
--
-- One live suppression per tenant and address: live_email_hash is NULL once the row is soft-deleted
-- ("released"), so a released address can be suppressed again by a new row, and restoring the old one is
-- refused while a new one is live. Hard delete erases the row and with it the address. Erasing the tenant
-- erases its suppressions (delete rules, docs/PLAN.md section 5).
CREATE TABLE IF NOT EXISTS suppressions (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    email_hash VARCHAR(64) NOT NULL,
    -- VARCHAR, not CHAR: MariaDB refuses a stored generated column over a CHAR column (its value would
    -- depend on the PAD_CHAR_TO_FULL_LENGTH mode).
    live_email_hash VARCHAR(64) AS (IF(deleted_at IS NULL, email_hash, NULL)) PERSISTENT,
    email_encrypted TEXT NOT NULL,
    reason ENUM('complained','hard_bounced','invalid','unsubscribed','manual') NOT NULL,
    source ENUM('manual','import','feedback') NOT NULL,
    note VARCHAR(500) NOT NULL DEFAULT '',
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
    UNIQUE KEY uq_suppressions_public_id (public_id),
    UNIQUE KEY uq_suppressions_live_email (tenant_id, live_email_hash),
    KEY ix_suppressions_list (tenant_id, deleted_at, public_id),
    KEY ix_suppressions_email (tenant_id, email_hash),
    CONSTRAINT fk_suppressions_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
