-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1491 (#1427 S5): a mailbox's protocols are the core's and those the mail server's extensions declare,
-- which the core does not know by name. The column becomes a list of names separated by commas, as the SET column
-- wrote it, so it can hold any extension's protocol; every row keeps exactly the value it had. The names are checked
-- by the control plane against the core's protocols and the extension list (MailboxService), each of package ext's
-- form, at most 32 of at most 32 characters.
-- Undo: database/rollbacks/0051_mailbox_protocols_any_extension.sql.
ALTER TABLE mailboxes MODIFY COLUMN protocols VARCHAR(1100) NOT NULL DEFAULT 'imap,pop3,smtp,jmap,caldav';
