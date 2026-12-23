-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1754 (slice S2 of the plan #1718, gap G1 of the go-live plan #1689; the owner's go of 2026-12-22,
-- question #2650): forwarding a mailbox's mail to one outside address.
--
-- mailboxes.forward_to is that address, NULL for none, the default for every mailbox and shared mailbox that exists.
-- Its domain is in lower case; the local part is kept as it was typed, since only the receiver knows what it means.
--
-- mail_forward_domains are the domains a mailbox may forward to, kept by platform operators. It starts empty, so nothing
-- can be forwarded until one is added. Removing a domain leaves the addresses saved, but they are no longer told to
-- mk-mail; adding it back tells them again. A system table (no tenant_id): one list for the whole platform.
--
-- Additive only. Undo: database/rollbacks/0068_mailbox_forward_to.sql.
ALTER TABLE mailboxes ADD COLUMN IF NOT EXISTS forward_to VARCHAR(254) NULL DEFAULT NULL AFTER quota_messages;

CREATE TABLE IF NOT EXISTS mail_forward_domains (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    domain VARCHAR(253) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    created_at DATETIME(3) NOT NULL,
    created_by_label VARCHAR(254) NOT NULL,
    UNIQUE KEY uq_mail_forward_domains_public_id (public_id),
    UNIQUE KEY uq_mail_forward_domains_domain (domain)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
