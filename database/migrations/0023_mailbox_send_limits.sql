-- M2.6 (work item #432): per-mailbox send limits and the pause for sending (docs/MAILSERVER.md section 6, "The abuse
-- plan"). A mailbox may hand at most send_limit_hour recipients on other domains to the sending path per UTC clock
-- hour and send_limit_day per UTC day, on top of the tenant's daily limit. Defaults: 500 and 2,000.
--
-- The pause for sending is not the mailbox's state: a mailbox paused for sending still logs in and reads its mail;
-- only its outbound submissions are refused until a person resumes it. sending_paused_at is when it was paused, and
-- sending_paused_reason says why in words.
ALTER TABLE mailboxes ADD COLUMN IF NOT EXISTS send_limit_hour INT UNSIGNED NOT NULL DEFAULT 500 AFTER protocols;
ALTER TABLE mailboxes ADD COLUMN IF NOT EXISTS send_limit_day INT UNSIGNED NOT NULL DEFAULT 2000 AFTER send_limit_hour;
ALTER TABLE mailboxes ADD COLUMN IF NOT EXISTS sending_paused_at DATETIME(3) NULL AFTER state;
ALTER TABLE mailboxes ADD COLUMN IF NOT EXISTS sending_paused_reason VARCHAR(255) NULL AFTER sending_paused_at;

-- What a mailbox handed to the sending path, per UTC clock hour: the recipients (each counted once per message),
-- how many of them it had never sent to before, and whether a submission was refused for the hourly limit that
-- hour. Rows older than two days are not needed and are removed as new ones are written. Only counts: no address.
CREATE TABLE IF NOT EXISTS mailbox_send_hours (
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NOT NULL,
    hour_start DATETIME NOT NULL,
    recipients INT UNSIGNED NOT NULL DEFAULT 0,
    new_recipients INT UNSIGNED NOT NULL DEFAULT 0,
    limit_hit TINYINT(1) NOT NULL DEFAULT 0,
    PRIMARY KEY (mailbox_id, hour_start),
    KEY ix_mailbox_send_hours_tenant (tenant_id),
    CONSTRAINT fk_mailbox_send_hours_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_mailbox_send_hours_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
