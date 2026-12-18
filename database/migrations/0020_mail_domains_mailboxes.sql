-- M1.14 (work item #416): the rows the mail server (mk-mail, docs/MAILSERVER.md) asks about through the internal
-- API /internal/v1: the domains a tenant receives mail for, and its mailboxes. The resources on top of them (the API,
-- MCP and the screens) come with M1.15 (#417).
--
-- A tenant's mail is stored under its own directory in mk-mail's store, named by a UUID that is never reused:
-- tenants.mail_store_id, set when the tenant gets its first mail domain. A mailbox's directory is mailboxes.store_id.
-- Neither is shown to people; the public ids are.
ALTER TABLE tenants ADD COLUMN IF NOT EXISTS mail_store_id CHAR(36) NULL AFTER status;
ALTER TABLE tenants ADD UNIQUE KEY IF NOT EXISTS uq_tenants_mail_store_id (mail_store_id);

-- A domain the tenant receives mail for. Separate from sending_domains: receiving needs no SES connection (decision
-- D7: local recipients work without one), and a domain may receive without sending through Mailkern. One live row per
-- domain across all tenants, so an address belongs to one tenant only: live_domain is NULL once soft-deleted.
CREATE TABLE IF NOT EXISTS mail_domains (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    domain VARCHAR(253) NOT NULL,
    live_domain VARCHAR(253) AS (IF(deleted_at IS NULL, domain, NULL)) PERSISTENT,
    inbound_enabled TINYINT(1) NOT NULL DEFAULT 1,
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
    UNIQUE KEY uq_mail_domains_public_id (public_id),
    UNIQUE KEY uq_mail_domains_live_domain (live_domain),
    KEY ix_mail_domains_list (tenant_id, deleted_at, public_id),
    CONSTRAINT fk_mail_domains_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- A mailbox: an address in one of the tenant's mail domains, its password (an Argon2id hash, never the password),
-- its quota (NULL: no limit) and the protocols it may use. One live row per address across all tenants. store_id
-- names its directory in mk-mail's store and is never reused, not even after the row is erased.
CREATE TABLE IF NOT EXISTS mailboxes (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mail_domain_id BIGINT UNSIGNED NOT NULL,
    local_part VARCHAR(64) NOT NULL,
    address VARCHAR(254) NOT NULL,
    live_address VARCHAR(254) AS (IF(deleted_at IS NULL, address, NULL)) PERSISTENT,
    store_id CHAR(36) NOT NULL,
    password_hash VARCHAR(255) NOT NULL,
    quota_bytes BIGINT UNSIGNED NULL,
    quota_messages INT UNSIGNED NULL,
    protocols SET('imap','pop3','smtp','jmap') NOT NULL DEFAULT 'imap,pop3,smtp,jmap',
    state ENUM('active','paused') NOT NULL DEFAULT 'active',
    password_changed_at DATETIME(3) NOT NULL,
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
    UNIQUE KEY uq_mailboxes_public_id (public_id),
    UNIQUE KEY uq_mailboxes_store_id (store_id),
    UNIQUE KEY uq_mailboxes_live_address (live_address),
    KEY ix_mailboxes_list (tenant_id, deleted_at, public_id),
    KEY ix_mailboxes_domain (mail_domain_id),
    CONSTRAINT fk_mailboxes_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_mailboxes_domain FOREIGN KEY (mail_domain_id) REFERENCES mail_domains (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
