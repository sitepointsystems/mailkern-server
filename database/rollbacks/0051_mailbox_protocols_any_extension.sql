-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0051_mailbox_protocols_any_extension.sql (work item #1491). The migrator only goes
-- forward, so this file is run by hand, and only together with going back to an image from before #1491: an image
-- that has 0051 applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- The column goes back to a SET of the core's protocols. A SET cannot hold an extension's protocol, so each row keeps
-- only the core's protocols it has; an extension protocol a mailbox had turned on is dropped from its row, and has to
-- be turned on again after the image from before #1491 is back (its own migration adds it to the SET again).
UPDATE mailboxes SET protocols = CONCAT_WS(',',
    IF(FIND_IN_SET('imap', protocols), 'imap', NULL),
    IF(FIND_IN_SET('pop3', protocols), 'pop3', NULL),
    IF(FIND_IN_SET('smtp', protocols), 'smtp', NULL),
    IF(FIND_IN_SET('jmap', protocols), 'jmap', NULL),
    IF(FIND_IN_SET('caldav', protocols), 'caldav', NULL));
ALTER TABLE mailboxes MODIFY COLUMN protocols SET('imap','pop3','smtp','jmap','caldav') NOT NULL DEFAULT 'imap,pop3,smtp,jmap,caldav';
