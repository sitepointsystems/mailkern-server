-- M6.5 (work item #455): DMARC and TLS reports read in (docs/MAILSERVER.md section 7; the owner's yes to question 653).
--
-- mk-mail reads the DMARC aggregate reports (RFC 9990) and SMTP TLS reports (RFC 8460) that arrive as mail in a
-- mailbox, within hard size limits (mailserver/internal/reportin), and posts a summary of each
-- (POST /internal/v1/inbound-reports). One row per tenant, kind, reporting organisation and report id: a report
-- delivered to two of the tenant's mailboxes, or posted again, is one row. Kept only when the report is about one
-- of the tenant's own domains (a mail or sending domain, the same name or one under the other). The message stays
-- in the mailbox as it came; this is what it said, in summary: totals and at most 500 rows (source IP, disposition,
-- DKIM and SPF as the reporter evaluated them, the header From domain; for TLS the result, the sending MTA and the
-- receiving MX). Rows are kept KEEP_DAYS (400) days after they came in.
CREATE TABLE IF NOT EXISTS mail_inbound_reports (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NOT NULL,
    kind VARCHAR(6) CHARACTER SET ascii NOT NULL,
    org_name VARCHAR(255) NOT NULL,
    report_id VARCHAR(255) NOT NULL,
    report_key CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    policy_domain VARCHAR(253) NOT NULL,
    policy VARCHAR(64) CHARACTER SET ascii NOT NULL,
    begin_at DATETIME NOT NULL,
    end_at DATETIME NOT NULL,
    messages BIGINT UNSIGNED NOT NULL,
    passed BIGINT UNSIGNED NOT NULL,
    failed BIGINT UNSIGNED NOT NULL,
    records INT UNSIGNED NOT NULL,
    skipped INT UNSIGNED NOT NULL,
    rows_dropped INT UNSIGNED NOT NULL,
    summary_rows MEDIUMTEXT NOT NULL,
    trace_id VARCHAR(40) CHARACTER SET ascii NULL,
    received_at DATETIME(3) NOT NULL,
    created_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_mail_inbound_reports_public_id (public_id),
    UNIQUE KEY uq_mail_inbound_reports_report (tenant_id, kind, report_key),
    KEY ix_mail_inbound_reports_list (tenant_id, id),
    KEY ix_mail_inbound_reports_created (created_at),
    CONSTRAINT fk_mail_inbound_reports_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_mail_inbound_reports_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
