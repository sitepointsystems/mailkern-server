-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0064_tenant_mail_defaults.sql (work item #1550). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1550: an image that has 0064
-- applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- The tenants' default quotas are lost with it; the quotas already copied into mailboxes stay. The storage caps in
-- tenants.limits stay too, and an older build ignores them.
ALTER TABLE tenants
    DROP COLUMN IF EXISTS mail_default_quota_bytes,
    DROP COLUMN IF EXISTS mail_default_quota_messages;
DELETE FROM schema_migrations WHERE name = '0064_tenant_mail_defaults';
