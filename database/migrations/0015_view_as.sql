-- Work item #334: a platform operator views as a user to check the account before handing over its
-- initial password. One row per view-as: requested with a one-time ticket bound to the operator's own
-- session, started when the operator's browser opens it (a session of the user, marked with view_as_id),
-- ended when the operator returns or after its time limit. Start and end are also audit events.

CREATE TABLE IF NOT EXISTS view_as (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    operator_user_id BIGINT UNSIGNED NOT NULL,
    operator_session_id BIGINT UNSIGNED NOT NULL,
    target_user_id BIGINT UNSIGNED NOT NULL,
    ticket_hash CHAR(64) NULL,
    ticket_expires_at DATETIME(3) NOT NULL,
    session_id BIGINT UNSIGNED NULL,
    ip VARCHAR(45) NOT NULL,
    created_at DATETIME(3) NOT NULL,
    started_at DATETIME(3) NULL,
    expires_at DATETIME(3) NULL,
    ended_at DATETIME(3) NULL,
    end_reason VARCHAR(16) NULL,
    UNIQUE KEY uq_view_as_public_id (public_id),
    UNIQUE KEY uq_view_as_ticket (ticket_hash),
    KEY ix_view_as_open (ended_at, expires_at),
    KEY ix_view_as_target (target_user_id),
    CONSTRAINT fk_view_as_operator FOREIGN KEY (operator_user_id) REFERENCES users (id) ON DELETE CASCADE,
    CONSTRAINT fk_view_as_target FOREIGN KEY (target_user_id) REFERENCES users (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

ALTER TABLE sessions ADD COLUMN IF NOT EXISTS view_as_id BIGINT UNSIGNED NULL AFTER user_id;
