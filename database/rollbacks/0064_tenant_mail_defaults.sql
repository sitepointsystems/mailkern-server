-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0064_tenant_mail_defaults.sql (work item #1550). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1550: an image that has 0064
-- applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- The tenants' default quotas are lost with it; the quotas already copied into mailboxes stay. The storage caps in
-- tenants.limits stay too, and an older build ignores them. The storage notices (mail_storage_high and
-- mail_storage_full) are deleted before their kinds are narrowed away: an older build knows neither, and a build with
-- 0064 opens them again at its next check while a tenant is still over the level.
ALTER TABLE tenants
    DROP COLUMN IF EXISTS mail_default_quota_bytes,
    DROP COLUMN IF EXISTS mail_default_quota_messages;
DELETE FROM notices WHERE kind IN ('mail_storage_high', 'mail_storage_full');
ALTER TABLE notices
    MODIFY kind ENUM('webhook_endpoint_disabled') NOT NULL;
DELETE FROM schema_migrations WHERE name = '0064_tenant_mail_defaults';
