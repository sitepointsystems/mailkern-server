-- Work item #304: notices, what Mailkern has to tell a tenant's owners. The first kind: a webhook endpoint that
-- Mailkern disabled after its failure streak. A notice is shown in the app to the people who hold notices:read
-- in the tenant (owners, by default) until one of them dismisses it, or until its cause is gone (the endpoint
-- is resumed or deleted: resolved). It carries words and the subject's public id, never an endpoint's URL,
-- which may hold a secret. email_state records whether the owners were also told by e-mail through the
-- tenant's own sending (sent), why not (skipped, with the note), or that the job has not run yet (pending).
-- Append-only but for its state; erased with the tenant, and after the tenant's ledger period once closed
-- (slice 13's retention purge).
CREATE TABLE IF NOT EXISTS notices (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    kind ENUM('webhook_endpoint_disabled') NOT NULL,
    subject_type VARCHAR(40) NOT NULL,
    subject_public_id VARCHAR(40) NOT NULL,
    title VARCHAR(200) NOT NULL,
    body VARCHAR(1000) NOT NULL,
    state ENUM('open','dismissed','resolved') NOT NULL DEFAULT 'open',
    email_state ENUM('pending','sent','skipped') NOT NULL DEFAULT 'pending',
    email_note VARCHAR(255) NULL,
    created_at DATETIME(3) NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    closed_at DATETIME(3) NULL,
    closed_by_label VARCHAR(255) NULL,
    UNIQUE KEY uq_notices_public_id (public_id),
    KEY ix_notices_list (tenant_id, state, public_id),
    KEY ix_notices_subject (tenant_id, subject_type, subject_public_id, state),
    KEY ix_notices_retention (tenant_id, state, created_at),
    CONSTRAINT fk_notices_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
