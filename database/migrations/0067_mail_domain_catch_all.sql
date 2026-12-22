-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1704 (slice S2 of the plan #1695; the owner's go of 2026-12-21, questions #2598, #2600 and #2620): the
-- catch-all of a mail domain (docs/MAILSERVER.md section 1).
--
-- catch_all_mailbox_id is the mailbox that receives mail to an address in the domain that is no mailbox and no alias.
-- NULL is off, the default, for the domains that exist: they keep refusing unknown addresses (550 5.1.1). It is a
-- mailbox of the same tenant, in any of its mail domains (MailDomainService checks that). Erasing the mailbox turns the
-- catch-all off; a deleted one that can still be restored stays here and receives nothing meanwhile.
--
-- Additive only. Undo: database/rollbacks/0067_mail_domain_catch_all.sql.
ALTER TABLE mail_domains ADD COLUMN IF NOT EXISTS catch_all_mailbox_id BIGINT UNSIGNED NULL DEFAULT NULL AFTER inbound_enabled;
ALTER TABLE mail_domains ADD CONSTRAINT fk_mail_domains_catch_all FOREIGN KEY IF NOT EXISTS (catch_all_mailbox_id) REFERENCES mailboxes (id) ON DELETE SET NULL;
