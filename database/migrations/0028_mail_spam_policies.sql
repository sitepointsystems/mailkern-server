-- M1.11 part 2 (work item #528): the tenant's spam policy (docs/MAILSERVER.md section 4, "Outcomes per tenant policy").
--
-- The score from which each outcome applies, in tenths of a point (50 is 5.0 points), or NULL when the tenant has
-- turned that outcome off. Those that are on rise from tag to quarantine to reject, each from 0.1 to 999.9 points,
-- so GTUBE (1000 points) always reaches the strictest outcome that is on; it cannot be turned off. A tenant without a
-- row has the defaults: 5, 10 and 15. One row per tenant, gone with the tenant.
CREATE TABLE IF NOT EXISTS mail_spam_policies (
    tenant_id BIGINT UNSIGNED NOT NULL PRIMARY KEY,
    tag_score SMALLINT UNSIGNED NULL,
    quarantine_score SMALLINT UNSIGNED NULL,
    reject_score SMALLINT UNSIGNED NULL,
    version INT UNSIGNED NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    updated_by_label VARCHAR(254) NOT NULL,
    CONSTRAINT fk_mail_spam_policies_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
