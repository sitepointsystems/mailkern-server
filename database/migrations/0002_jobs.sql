-- Durable jobs with leases, their attempts, the dead-letter list and the scheduler's run log. Copied
-- from HeySender (0001_foundation.sql) with account_id and workspace_id replaced by tenant_id. The
-- foreign key from jobs.tenant_id to tenants arrives with the tenants table; system jobs keep NULL.
CREATE TABLE IF NOT EXISTS jobs (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NULL,
    type VARCHAR(80) NOT NULL,
    lane VARCHAR(24) NOT NULL DEFAULT 'default',
    payload JSON NOT NULL,
    state ENUM('queued','running','completed','cancelled','dead') NOT NULL DEFAULT 'queued',
    priority TINYINT NOT NULL DEFAULT 5,
    available_at DATETIME(3) NOT NULL,
    lease_until DATETIME(3) NULL,
    lease_owner VARCHAR(80) NULL,
    attempts INT UNSIGNED NOT NULL DEFAULT 0,
    max_attempts INT UNSIGNED NOT NULL DEFAULT 5,
    progress JSON NULL,
    result JSON NULL,
    last_error TEXT NULL,
    unique_key VARCHAR(120) NULL,
    cancel_requested TINYINT(1) NOT NULL DEFAULT 0,
    started_at DATETIME(3) NULL,
    finished_at DATETIME(3) NULL,
    created_at DATETIME(3) NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_jobs_public_id (public_id),
    UNIQUE KEY uq_jobs_unique_key (unique_key),
    KEY ix_jobs_claim (lane, state, available_at, priority),
    KEY ix_jobs_lease (state, lease_until),
    KEY ix_jobs_finished (state, finished_at),
    KEY ix_jobs_tenant (tenant_id, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS job_attempts (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    job_id BIGINT UNSIGNED NOT NULL,
    attempt INT UNSIGNED NOT NULL,
    worker VARCHAR(80) NOT NULL,
    status ENUM('running','completed','failed','released') NOT NULL DEFAULT 'running',
    error TEXT NULL,
    started_at DATETIME(3) NOT NULL,
    finished_at DATETIME(3) NULL,
    KEY ix_job_attempts_job (job_id),
    CONSTRAINT fk_job_attempts_job FOREIGN KEY (job_id) REFERENCES jobs(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dead_letters (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    job_id BIGINT UNSIGNED NOT NULL,
    type VARCHAR(80) NOT NULL,
    payload JSON NOT NULL,
    error TEXT NULL,
    created_at DATETIME(3) NOT NULL,
    KEY ix_dead_letters_type (type, created_at),
    KEY ix_dead_letters_job (job_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS scheduler_runs (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    task VARCHAR(80) NOT NULL,
    status ENUM('running','ok','error') NOT NULL DEFAULT 'running',
    detail VARCHAR(4000) NULL,
    started_at DATETIME(3) NOT NULL,
    finished_at DATETIME(3) NULL,
    KEY ix_scheduler_runs_task (task, started_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
