-- M2.2 (work item #428): the DKIM keys of the mail domains (docs/MAILSERVER.md, section 5, "DKIM signing").
--
-- Each mail domain has its own keys, made in pairs when the domain is added or its keys are rotated: RSA 2048
-- (rsa-sha256) and Ed25519 (ed25519-sha256, RFC 8463), with the selectors mailkern-YYYYMMr and mailkern-YYYYMMe.
-- The private key is PKCS #8 DER, encrypted as a tenant's SES secret is (Shared\Crypto\Encryptor, with the domain's
-- public id and the selector sealed in), and is only ever decrypted for mk-mail through /internal/v1/dkim-keys. The
-- public key is the p= value of the TXT record the domain publishes.
--
-- dns_status is what the last check of that record found. mk-mail signs only with keys whose record was found, the
-- newest per algorithm. A rotation sets retire_after on the old pair to seven days later; after that the old pair
-- is removed, so its record can go too.
CREATE TABLE IF NOT EXISTS mail_dkim_keys (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mail_domain_id BIGINT UNSIGNED NOT NULL,
    selector VARCHAR(63) NOT NULL,
    algorithm ENUM('rsa-sha256','ed25519-sha256') NOT NULL,
    public_key TEXT NOT NULL,
    private_key_encrypted TEXT NOT NULL,
    dns_status ENUM('pending','found','missing','mismatch') NOT NULL DEFAULT 'pending',
    dns_seen VARCHAR(1000) NULL,
    checked_at DATETIME(3) NULL,
    retire_after DATETIME(3) NULL,
    created_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_mail_dkim_keys_selector (mail_domain_id, selector),
    KEY ix_mail_dkim_keys_tenant (tenant_id),
    CONSTRAINT fk_mail_dkim_keys_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_mail_dkim_keys_domain FOREIGN KEY (mail_domain_id) REFERENCES mail_domains (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
