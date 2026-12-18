-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #468 (M8.3, docs/MAILSERVER.md section 7): litigation hold, on one mailbox or on every mailbox of a
-- tenant (the owner's yes of 2026-12-12, question #1036). While a hold is on, mk-mail keeps every message the mailbox
-- loses, by a client or by retention, in its hold area (mailserver/internal/store/hold.go), and the mailbox or tenant
-- cannot be erased. *_hold_at is when the hold was placed (NULL: no hold), *_hold_reason what the person who placed it
-- wrote (a case or matter reference), *_hold_by_label who placed it. Every existing row has no hold, as before.
-- The retention days of M8.3 (mail_trash_days, mail_junk_days, mail_days) need no column: they are keys of the
-- existing tenants.retention JSON.
-- Undo: database/rollbacks/0040_litigation_hold.sql.
ALTER TABLE mailboxes ADD COLUMN IF NOT EXISTS hold_at DATETIME(3) NULL AFTER sending_paused_reason;
ALTER TABLE mailboxes ADD COLUMN IF NOT EXISTS hold_reason VARCHAR(255) NULL AFTER hold_at;
ALTER TABLE mailboxes ADD COLUMN IF NOT EXISTS hold_by_label VARCHAR(254) NULL AFTER hold_reason;

ALTER TABLE tenants ADD COLUMN IF NOT EXISTS mail_hold_at DATETIME(3) NULL AFTER retention;
ALTER TABLE tenants ADD COLUMN IF NOT EXISTS mail_hold_reason VARCHAR(255) NULL AFTER mail_hold_at;
ALTER TABLE tenants ADD COLUMN IF NOT EXISTS mail_hold_by_label VARCHAR(254) NULL AFTER mail_hold_reason;
