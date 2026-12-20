-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1571, slice S4 of the plan "Mailkern: erase an erased mailbox's mail from the store" (#1546, decision E1,
-- the owner's go of 2026-12-19): the erasures of mk-mail's store that the control plane still has to see through.
--
-- A row is written in the same transaction that erases a mailbox's, a shared mailbox's or a tenant's rows
-- (MailServer\MailStoreErasures), so the store ids are never lost with the row. The scheduled task mail_store.erase
-- sends each pending row to mk-mail (POST /internal/v1/erasures), with a growing pause after a failure, until mk-mail
-- answers erased; done_at and counts are then set and the row stays, so a restore of the whole server can still skip
-- what was erased (bin/mailkern mail:erased-store-ids).
--
-- kind is mailbox (a mailbox, a shared mailbox or a linked account's copy: target_public_id is its mbx_ or lnk_ id) or
-- tenant (target_public_id its ten_ id), for the audit event mailbox.store_erased or tenant.store_erased once done.
-- It holds store ids, public ids, dates and counts only: never an address, a name or a subject. tenant_id is the tenant whose
-- mailbox was erased while that tenant exists, and NULL for a tenant's own erasure or once the tenant is erased too,
-- so it is a system table: the rows outlive the tenant on purpose.
--
-- Additive only. Undo: database/rollbacks/0062_mail_store_erasures.sql.
CREATE TABLE IF NOT EXISTS mail_store_erasures (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    public_id VARCHAR(40) CHARACTER SET ascii NOT NULL,
    tenant_id BIGINT UNSIGNED NULL,
    tenant_store_id CHAR(36) CHARACTER SET ascii NOT NULL,
    mailbox_store_id CHAR(36) CHARACTER SET ascii NULL,
    kind VARCHAR(8) CHARACTER SET ascii NOT NULL,
    target_public_id VARCHAR(40) CHARACTER SET ascii NOT NULL,
    requested_at DATETIME(3) NOT NULL,
    next_attempt_at DATETIME(3) NOT NULL,
    done_at DATETIME(3) NULL,
    attempts INT UNSIGNED NOT NULL DEFAULT 0,
    last_error VARCHAR(64) CHARACTER SET ascii NULL,
    counts VARCHAR(512) CHARACTER SET ascii NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_mail_store_erasures_public_id (public_id),
    KEY ix_mail_store_erasures_pending (done_at, next_attempt_at),
    KEY ix_mail_store_erasures_store (tenant_store_id, mailbox_store_id),
    CONSTRAINT fk_mail_store_erasures_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
