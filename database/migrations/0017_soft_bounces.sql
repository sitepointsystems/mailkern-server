-- Work item #291: suppress an address that keeps soft-bouncing. A tenant's rule (bounce_days, within_days; each
-- null for "not set": the parent's for a child, else Mailkern's default) as JSON beside limits and retention, and
-- the suppression reason soft_bounced, ranked after hard_bounced (Suppressions\Suppression::REASONS).
ALTER TABLE tenants ADD COLUMN IF NOT EXISTS soft_bounces TEXT NULL AFTER retention;

ALTER TABLE suppressions MODIFY COLUMN reason ENUM('complained','hard_bounced','soft_bounced','invalid','unsubscribed','manual') NOT NULL;
