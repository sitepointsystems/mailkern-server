-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1550, slice S1 of the plan "Mailkern: tenant default quota and total storage cap" (decision Q1, the
-- owner's go of 2026-12-19): the tenant's default mailbox quota, copied into each new mailbox and shared mailbox
-- that is created without a quota of its own (decision Q3). NULL: no default, as before.
--
-- The tenant's total storage cap needs no column: it is two keys of tenants.limits (mail_storage_bytes,
-- mail_storage_messages), which an older build ignores.
--
-- Slice S4 (decision Q9, and the owner's answer of 2026-12-20 to widen the kinds in this migration): the notices at
-- 90 % (mail_storage_high) and at 100 % (mail_storage_full) of the tenant's storage cap.
--
-- Additive only, and it touches no row. Undo: database/rollbacks/0064_tenant_mail_defaults.sql.
ALTER TABLE tenants
    ADD COLUMN IF NOT EXISTS mail_default_quota_bytes BIGINT UNSIGNED NULL,
    ADD COLUMN IF NOT EXISTS mail_default_quota_messages INT UNSIGNED NULL;
ALTER TABLE notices
    MODIFY kind ENUM('webhook_endpoint_disabled', 'mail_storage_high', 'mail_storage_full') NOT NULL;
