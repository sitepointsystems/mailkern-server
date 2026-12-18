-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0040_litigation_hold.sql (work item #468). The migrator only goes forward, so this file
-- is run by hand, and only together with going back to an image from before #468: an image that has 0040 applies it
-- again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every litigation hold is lifted by this: an image from before #468 knows none, so its mk-mail keeps nothing a
-- mailbox loses, and a held mailbox or tenant can be erased again. What mk-mail already kept stays in its store's
-- hold areas (tenants/<tenant>/holds/) until a person removes it. Write the holds down before you run this.
ALTER TABLE mailboxes DROP COLUMN IF EXISTS hold_by_label;
ALTER TABLE mailboxes DROP COLUMN IF EXISTS hold_reason;
ALTER TABLE mailboxes DROP COLUMN IF EXISTS hold_at;
ALTER TABLE tenants DROP COLUMN IF EXISTS mail_hold_by_label;
ALTER TABLE tenants DROP COLUMN IF EXISTS mail_hold_reason;
ALTER TABLE tenants DROP COLUMN IF EXISTS mail_hold_at;
DELETE FROM schema_migrations WHERE name = '0040_litigation_hold';
