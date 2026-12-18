-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #941 (M8.2b, docs/MAILSERVER.md section 7): shared mailboxes and their members for the control plane's
-- mailboxes, as mk-mail's mailbox file has had them since M8.2 (#467).
--
-- A shared mailbox is a row of mailboxes with kind 'shared': it has an address in one of the tenant's mail domains,
-- receives mail, has a store id and a quota like any mailbox, but never logs in. Its password_hash is '!', which no
-- password matches (MailDirectory::authenticate refuses a shared mailbox before it looks), and it may use no protocol.
-- Its members are other mailboxes of the same tenant that are not shared; each reaches its folders with every right
-- but changing the rights (mk-mail's internal/acl). At most 1,000 members a shared mailbox (the service checks it).
-- A member row goes with either mailbox when that is erased; a deleted mailbox is not a member while it is deleted,
-- and is one again when it is restored. Every existing row stays a 'user' mailbox, as it was.
-- Undo: database/rollbacks/0039_shared_mailboxes.sql.
ALTER TABLE mailboxes ADD COLUMN IF NOT EXISTS kind ENUM('user','shared') NOT NULL DEFAULT 'user' AFTER address;

CREATE TABLE IF NOT EXISTS mailbox_members (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NOT NULL,
    member_id BIGINT UNSIGNED NOT NULL,
    created_at DATETIME(3) NOT NULL,
    created_by_label VARCHAR(254) NOT NULL,
    UNIQUE KEY uq_mailbox_members (mailbox_id, member_id),
    KEY ix_mailbox_members_member (member_id),
    KEY ix_mailbox_members_tenant (tenant_id),
    CONSTRAINT fk_mailbox_members_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_mailbox_members_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE,
    CONSTRAINT fk_mailbox_members_member FOREIGN KEY (member_id) REFERENCES mailboxes (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
