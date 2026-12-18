-- M1.11 part 3 (work item #529): allow and block lists, and the quarantine list (docs/MAILSERVER.md section 4).
--
-- A sender rule allows or blocks a sender for the whole tenant (mailbox_id NULL) or for one mailbox: an address
-- ("someone@example.com") or a domain ("example.com", and its subdomains), in lower case. One rule per sender on each
-- level, so a sender is either allowed or blocked there. mk-mail gets the rules of the mailbox and its tenant in the
-- recipients answer. At most 200 rules a tenant in all (the service checks it), so an answer stays within 64 KiB.
-- The sender is kept in clear: the tenant typed it, and it is shown back to the tenant; it is no recipient's data.
CREATE TABLE IF NOT EXISTS mail_sender_rules (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NULL,
    mailbox_key BIGINT UNSIGNED AS (IFNULL(mailbox_id, 0)) STORED,
    action VARCHAR(5) CHARACTER SET ascii NOT NULL,
    sender VARCHAR(254) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    created_at DATETIME(3) NOT NULL,
    created_by_label VARCHAR(254) NOT NULL,
    UNIQUE KEY uq_mail_sender_rules_public_id (public_id),
    UNIQUE KEY uq_mail_sender_rules_sender (tenant_id, mailbox_key, sender),
    KEY ix_mail_sender_rules_mailbox (mailbox_id),
    CONSTRAINT fk_mail_sender_rules_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_mail_sender_rules_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- A message held in a mailbox's quarantine: written when the trace's quarantined event arrives (MailTrace::ingest).
-- The message itself stays in mk-mail's store (tenants/<tenant>/quarantine/<mailbox>/<blob>.eml); this row names it
-- by its blob id and says what became of it: held, released into the Inbox, or deleted. The sender, the Message-ID
-- and the score are read from the trace, so they live as long as the trace does.
CREATE TABLE IF NOT EXISTS mail_quarantine (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NOT NULL,
    trace_id VARCHAR(40) NOT NULL,
    seq INT UNSIGNED NOT NULL,
    blob_id CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    size BIGINT UNSIGNED NOT NULL,
    verdict VARCHAR(16) CHARACTER SET ascii NOT NULL,
    held_at DATETIME(6) NOT NULL,
    state VARCHAR(10) CHARACTER SET ascii NOT NULL DEFAULT 'held',
    decided_at DATETIME(3) NULL,
    decided_by_label VARCHAR(254) NULL,
    UNIQUE KEY uq_mail_quarantine_public_id (public_id),
    UNIQUE KEY uq_mail_quarantine_blob (mailbox_id, blob_id),
    KEY ix_mail_quarantine_list (tenant_id, state, held_at),
    CONSTRAINT fk_mail_quarantine_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_mail_quarantine_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
