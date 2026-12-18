-- M5.2 (work item #445): mailbox aliases and app passwords (docs/MAILSERVER.md sections 1 and 5).
--
-- An alias is another address that delivers into a mailbox: in one of the tenant's live mail domains, one mailbox's
-- only, and never at the same time a live mailbox's address. The address is unique across all tenants for as long as
-- the alias exists, also while its mailbox is deleted (restoring the mailbox brings it back). An alias goes with its
-- mailbox when that is erased, and with its domain when that is erased. An alias of a deleted mailbox, or in a deleted
-- domain, receives nothing.
CREATE TABLE IF NOT EXISTS mail_aliases (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NOT NULL,
    mail_domain_id BIGINT UNSIGNED NOT NULL,
    address VARCHAR(254) NOT NULL,
    created_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_mail_aliases_address (address),
    KEY ix_mail_aliases_mailbox (mailbox_id),
    KEY ix_mail_aliases_tenant (tenant_id),
    CONSTRAINT fk_mail_aliases_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_mail_aliases_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE,
    CONSTRAINT fk_mail_aliases_domain FOREIGN KEY (mail_domain_id) REFERENCES mail_domains (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- An app password: a generated password for one mail client, so the mailbox's own password need not be typed into
-- every device, and one lost device is cut off without changing the others. It logs in wherever the mailbox's own
-- password does (the same protocols, the same pause). The password is shown once and kept only as an Argon2id hash;
-- its first group (selector) is kept in clear, so a login checks one hash, not every app password of the mailbox.
-- Revoking deletes the row. At most 10 a mailbox (the service checks it).
CREATE TABLE IF NOT EXISTS mailbox_app_passwords (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NOT NULL,
    name VARCHAR(100) NOT NULL,
    selector CHAR(4) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    password_hash VARCHAR(255) NOT NULL,
    last_used_at DATETIME(3) NULL,
    created_at DATETIME(3) NOT NULL,
    created_by_label VARCHAR(254) NOT NULL,
    UNIQUE KEY uq_mailbox_app_passwords_public_id (public_id),
    UNIQUE KEY uq_mailbox_app_passwords_selector (mailbox_id, selector),
    KEY ix_mailbox_app_passwords_tenant (tenant_id),
    CONSTRAINT fk_mailbox_app_passwords_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_mailbox_app_passwords_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
