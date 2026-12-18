-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1098 (docs/VIRUS-SCANNING.md section 3, slice V3): each tenant's virus policy, four settings next to its
-- spam policy.
--
-- virus_scan is on or off: whether the tenant's received mail is scanned. virus_action is what an infected message
-- gets: reject (refused in the SMTP session) or quarantine. virus_unscanned is what a message gets that could not be
-- scanned: defer (the sender tries again later) or accept. virus_outbound is on or off: whether the tenant's sent mail
-- is scanned, which slice V4 reads. The defaults are those of D15 to D18, for the rows that exist and for a tenant
-- without a row. Nothing is scanned until the mail server has a scanner (MK_MAIL_SCAN_ADDR).
--
-- Additive only. Undo: database/rollbacks/0045_virus_policy.sql.
ALTER TABLE mail_spam_policies ADD COLUMN IF NOT EXISTS virus_scan VARCHAR(3) CHARACTER SET ascii NOT NULL DEFAULT 'on' AFTER quarantine_digest;
ALTER TABLE mail_spam_policies ADD COLUMN IF NOT EXISTS virus_action VARCHAR(10) CHARACTER SET ascii NOT NULL DEFAULT 'reject' AFTER virus_scan;
ALTER TABLE mail_spam_policies ADD COLUMN IF NOT EXISTS virus_unscanned VARCHAR(6) CHARACTER SET ascii NOT NULL DEFAULT 'defer' AFTER virus_action;
ALTER TABLE mail_spam_policies ADD COLUMN IF NOT EXISTS virus_outbound VARCHAR(3) CHARACTER SET ascii NOT NULL DEFAULT 'on' AFTER virus_unscanned;
