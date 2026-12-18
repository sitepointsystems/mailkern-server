-- M5.1 (work item #444): the state of a mail domain's DNS records as a whole, for the domain screens and the scheduled
-- check (docs/MAILSERVER.md sections 6 and 7). Each record keeps its own result (mail_dkim_keys, mail_domain_records);
-- this is their summary, written by every check, by a person or by the scheduler:
--   unchecked   never checked;
--   complete    every record the domain should have was found (a DKIM key that is retiring does not count);
--   incomplete  at least one is missing, differs or was never found.
-- checked_at is when the last check ran; the scheduler picks domains by it. A check does not change the version, so
-- it never spoils a person's edit in progress.
ALTER TABLE mail_domains ADD COLUMN IF NOT EXISTS dns_status ENUM('unchecked','complete','incomplete') NOT NULL DEFAULT 'unchecked' AFTER inbound_enabled;
ALTER TABLE mail_domains ADD COLUMN IF NOT EXISTS checked_at DATETIME(3) NULL AFTER dns_status;
CREATE INDEX IF NOT EXISTS ix_mail_domains_check ON mail_domains (deleted_at, checked_at);
