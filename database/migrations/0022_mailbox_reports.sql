-- M2.5 (work item #431): delivery reports for mailbox senders (docs/MAILSERVER.md, section 5, "Bounces and feedback").
--
-- When the ledger records that a message a mailbox sent (created_by_type 'mailbox', M2.3) was not delivered, or is
-- still delayed a day after it was sent, a report waits here until mk-mail has put a delivery status notification
-- (RFC 3464) into that mailbox's Inbox: it asks for the waiting ones over /internal/v1/reports and confirms each.
-- One report per message and kind, so an event that arrives twice reports once.
--
-- status and diagnostic are what the provider said (an RFC 3463 code and its text), as delivery_events holds them;
-- the recipient's address is not stored here: it is read from the message, encrypted there, when mk-mail asks.
-- A report goes with its message and its mailbox.
CREATE TABLE IF NOT EXISTS mailbox_reports (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NOT NULL,
    message_id BIGINT UNSIGNED NOT NULL,
    kind ENUM('failed','delayed') NOT NULL,
    status VARCHAR(16) NOT NULL,
    diagnostic VARCHAR(1000) NULL,
    occurred_at DATETIME(3) NOT NULL,
    created_at DATETIME(3) NOT NULL,
    done_at DATETIME(3) NULL,
    UNIQUE KEY uq_mailbox_reports_public_id (public_id),
    UNIQUE KEY uq_mailbox_reports_message_kind (message_id, kind),
    KEY ix_mailbox_reports_waiting (done_at, id),
    CONSTRAINT fk_mailbox_reports_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_mailbox_reports_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE,
    CONSTRAINT fk_mailbox_reports_message FOREIGN KEY (message_id) REFERENCES messages (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
