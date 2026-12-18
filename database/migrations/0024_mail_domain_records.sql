-- M2.7 (work item #433): the MX, SPF and DMARC records of a mail domain, next to its DKIM records (M2.2, which keep
-- their check results in mail_dkim_keys). docs/MAILSERVER.md section 6, "DNS records generated per domain".
--
-- One row per domain and record, written by a check: what DNS showed, the status, and the value to publish. The value
-- is kept because the SPF value depends on what DNS showed: one SPF record per name (RFC 7208 3.2), so the tenant's
-- own record with include:amazonses.com added. A domain that was never checked has no rows: its records are pending.
CREATE TABLE IF NOT EXISTS mail_domain_records (
    tenant_id BIGINT UNSIGNED NOT NULL,
    mail_domain_id BIGINT UNSIGNED NOT NULL,
    purpose ENUM('mx','spf','dmarc') NOT NULL,
    value VARCHAR(1000) NOT NULL,
    status ENUM('pending','found','missing','mismatch') NOT NULL,
    seen VARCHAR(1000) NULL,
    note VARCHAR(300) NULL,
    checked_at DATETIME(3) NOT NULL,
    PRIMARY KEY (mail_domain_id, purpose),
    KEY ix_mail_domain_records_tenant (tenant_id),
    CONSTRAINT fk_mail_domain_records_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_mail_domain_records_domain FOREIGN KEY (mail_domain_id) REFERENCES mail_domains (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
