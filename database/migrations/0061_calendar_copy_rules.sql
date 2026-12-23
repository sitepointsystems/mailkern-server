-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1144, slice S2 (the plan "own calendars with a sync rule between them"): the copy rules between two
-- calendars of one mailbox. Slice S1 built the engine in mk-mail (mailserver/internal/caldav/copyrule.go); this table
-- keeps the rules the owner made, and the control plane hands each active one to mk-mail to run, after a change and
-- every 5 minutes. Nothing syncs unless a rule says so (decision 1): no rule is ever made by itself.
--
--   - calendar_a and calendar_b are the store ids of two calendars of the mailbox (mk-mail's ids, as calendars.list
--     gives them), never the same one; one rule per pair of calendars, whatever order they are named in (pair_key).
--   - direction is a_to_b, b_to_a or both; detail busy (the default: "Busy" and the times) or whole (title, place,
--     description and the video link; never attendees). all_day says whether all-day events marked busy are copied.
--   - state is active or paused. A paused rule is not run: its copies stay as they were until it is resumed or
--     removed. Removing a rule removes its copies in mk-mail first.
--   - last_run_* is what the last run did (its counts), or the reason it failed; null before the first run.
--
-- Additive only. Undo: database/rollbacks/0061_calendar_copy_rules.sql.
CREATE TABLE IF NOT EXISTS calendar_copy_rules (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NOT NULL,
    store_id CHAR(36) CHARACTER SET ascii NOT NULL,
    calendar_a CHAR(36) CHARACTER SET ascii NOT NULL,
    calendar_b CHAR(36) CHARACTER SET ascii NOT NULL,
    pair_key CHAR(73) CHARACTER SET ascii NOT NULL,
    direction VARCHAR(8) CHARACTER SET ascii NOT NULL,
    detail VARCHAR(8) CHARACTER SET ascii NOT NULL,
    all_day TINYINT(1) NOT NULL DEFAULT 1,
    state VARCHAR(16) CHARACTER SET ascii NOT NULL,
    last_run_at DATETIME(3) NULL,
    last_run_counts VARCHAR(255) CHARACTER SET ascii NULL,
    last_run_error VARCHAR(64) CHARACTER SET ascii NULL,
    version INT UNSIGNED NOT NULL DEFAULT 1,
    created_at DATETIME(3) NOT NULL,
    created_by_label VARCHAR(254) NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_calendar_copy_rules_public_id (public_id),
    UNIQUE KEY uq_calendar_copy_rules_store_id (store_id),
    UNIQUE KEY uq_calendar_copy_rules_pair (mailbox_id, pair_key),
    KEY ix_calendar_copy_rules_tenant (tenant_id),
    KEY ix_calendar_copy_rules_state (state, last_run_at),
    CONSTRAINT fk_calendar_copy_rules_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_calendar_copy_rules_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
