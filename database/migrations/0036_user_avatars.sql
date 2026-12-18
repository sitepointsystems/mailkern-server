-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #737: a person's profile picture, shown in the admin UI's header and account menu in place of their initials.
-- One row per person who uploaded one. `image` holds only Mailkern's own re-encoding (a 256 by 256 WebP with no
-- metadata), never the uploaded file. `version` is random per upload: the picture's URL carries it, so a browser may
-- cache it for a long time and a new picture gets a new URL. The row goes with the person (ON DELETE CASCADE), and a
-- tenant erase removes the pictures of the people it leaves without any tenant (TenantRepository::eraseWithChildren).
-- Undo: database/rollbacks/0036_user_avatars.sql (drops the table and this migration's record). No other table changes.
CREATE TABLE IF NOT EXISTS user_avatars (
    user_id BIGINT UNSIGNED NOT NULL PRIMARY KEY,
    version CHAR(16) NOT NULL,
    content_type VARCHAR(32) NOT NULL,
    bytes INT UNSIGNED NOT NULL,
    image MEDIUMBLOB NOT NULL,
    created_at DATETIME(3) NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    CONSTRAINT fk_user_avatars_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
