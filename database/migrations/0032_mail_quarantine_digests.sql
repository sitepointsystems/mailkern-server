-- M6.4 (work item #454): the quarantine digest (docs/MAILSERVER.md section 4; the owner's yes to question 643).
--
-- A tenant that sets quarantine_digest to daily or weekly gives each of its mailboxes, after each whole UTC day or
-- ISO week (Monday to Sunday) in which mail for it was held in quarantine, a plain-text digest of the messages still
-- held: when, from whom, the subject, when it expires. The control plane writes the message and mk-mail puts it
-- straight into the mailbox's Inbox (POST /internal/v1/quarantine/digest): nothing is sent out. Off by default.
ALTER TABLE mail_spam_policies ADD COLUMN IF NOT EXISTS quarantine_digest VARCHAR(6) CHARACTER SET ascii NOT NULL DEFAULT 'off' AFTER dmarc_reports;

-- One row per mailbox, frequency and period once that period is decided: sent (with the Inbox UID mk-mail gave it)
-- or skipped (nothing still held, the mailbox deleted or paused, no room in it). The row is what keeps a period from
-- being sent twice, and what the tenant sees; digest_id is the store's name for the message, so a repeated call
-- after a lost answer is recognised by mk-mail too. Counts only: no sender, no subject.
CREATE TABLE IF NOT EXISTS mail_quarantine_digests (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NOT NULL,
    frequency VARCHAR(6) CHARACTER SET ascii NOT NULL,
    period_start DATE NOT NULL,
    digest_id CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    held INT UNSIGNED NOT NULL,
    listed SMALLINT UNSIGNED NOT NULL,
    state VARCHAR(10) CHARACTER SET ascii NOT NULL,
    note VARCHAR(255) NOT NULL,
    uid INT UNSIGNED NULL,
    created_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_mail_quarantine_digests_public_id (public_id),
    UNIQUE KEY uq_mail_quarantine_digests_period (mailbox_id, frequency, period_start),
    KEY ix_mail_quarantine_digests_list (tenant_id, id),
    CONSTRAINT fk_mail_quarantine_digests_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_mail_quarantine_digests_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
