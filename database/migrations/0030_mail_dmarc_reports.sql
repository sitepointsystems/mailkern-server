-- M5.6 (work item #449): DMARC aggregate reports out (docs/MAILSERVER.md section 7; the owner's yes to question 591).
--
-- A tenant that turns dmarc_reports on reports, once a UTC day, on the mail its own mailboxes received: one aggregate
-- report per policy domain, built from its mail trace and sent to the domain's rua addresses through the tenant's own
-- SES, as notices are. Off by default: it mails third parties in the tenant's name and counts in its usage. Turning it
-- on gives a tenant without a policy row one with the default thresholds.
ALTER TABLE mail_spam_policies ADD COLUMN IF NOT EXISTS dmarc_reports TINYINT(1) NOT NULL DEFAULT 0 AFTER reject_score;

-- One row per tenant, policy domain and UTC day once that day is decided: sent, skipped (nothing to send to, or the
-- tenant cannot send) or failed (DNS gave no answer until the day was too old). The row is what keeps a day from
-- being reported twice, and what the tenant sees. Only domains and counts: no address, no source IP.
CREATE TABLE IF NOT EXISTS mail_dmarc_reports (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    policy_domain VARCHAR(253) CHARACTER SET ascii COLLATE ascii_general_ci NOT NULL,
    day DATE NOT NULL,
    report_id VARCHAR(80) CHARACTER SET ascii NOT NULL,
    messages INT UNSIGNED NOT NULL,
    records INT UNSIGNED NOT NULL,
    recipients TINYINT UNSIGNED NOT NULL DEFAULT 0,
    state VARCHAR(10) CHARACTER SET ascii NOT NULL,
    note VARCHAR(255) NOT NULL,
    submission_id VARCHAR(40) NULL,
    created_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_mail_dmarc_reports_public_id (public_id),
    UNIQUE KEY uq_mail_dmarc_reports_day (tenant_id, policy_domain, day),
    KEY ix_mail_dmarc_reports_list (tenant_id, id),
    CONSTRAINT fk_mail_dmarc_reports_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
