-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #969 (follow-up of M8.3): who may lift a litigation hold (the owner's yes of 2026-12-18, question #1795).
-- A hold is lifted only from a level above the one that placed it, and a platform operator may lift any hold. The
-- level is counted from the held tenant: 1, its own members and API keys; 2, its managing (parent) tenant's members
-- and keys; 3, a platform operator. *_hold_by_level is the level of whoever placed the hold; NULL, a hold placed before
-- this migration, counts as 1. Every existing row keeps its hold as it is.
-- Undo: database/rollbacks/0049_litigation_hold_level.sql.
ALTER TABLE mailboxes ADD COLUMN IF NOT EXISTS hold_by_level TINYINT UNSIGNED NULL AFTER hold_by_label;
ALTER TABLE tenants ADD COLUMN IF NOT EXISTS mail_hold_by_level TINYINT UNSIGNED NULL AFTER mail_hold_by_label;
