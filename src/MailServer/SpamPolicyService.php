<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * The tenant's spam policy (M1.11 part 2; docs/MAILSERVER.md section 4): read with spam:read, set with spam:write.
 * A tenant that never set one has the defaults (5, 10, 15), version 0. Each change is audited with the thresholds
 * before and after, and reaches mk-mail in the recipients answer (cached there for at most 60 s). The policy also
 * holds the switch for DMARC aggregate reports out (M5.6, DmarcReportService) and the quarantine digest's frequency
 * (M6.4, QuarantineDigestService), which only the control plane reads, and the virus policy (docs/VIRUS-SCANNING.md
 * section 3), which reaches mk-mail as the thresholds do.
 */
final class SpamPolicyService
{
    public const string NO_SENDING = 'DMARC reports go out through this tenant\'s own Amazon SES, from one of its verified sending domains, and it has none yet. Add an SES connection and verify a sending domain first, then turn reports on.';

    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
    ) {
    }

    public function get(Actor $actor, string $tenantPublicId): SpamPolicy
    {
        return $this->forTenant($this->tenant($actor, $tenantPublicId, Scope::SPAM_READ)->id);
    }

    /** The policy of a tenant by its id, for the mail server's answers: the defaults when it has none. */
    public function forTenant(int $tenantId): SpamPolicy
    {
        return SpamPolicy::fromRow($this->db->row('SELECT * FROM mail_spam_policies WHERE tenant_id = ?', [$tenantId]));
    }

    /**
     * Sets all three thresholds, from the version the caller saw (If-Match; 0 for the defaults), so a concurrent
     * change is never overwritten. The same thresholds again change nothing and keep the version.
     */
    public function update(Actor $actor, string $tenantPublicId, ?int $version, mixed $body): SpamPolicy
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SPAM_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag; "v0" for the defaults) so a concurrent change is not overwritten.');
        }
        if (!is_array($body) || $body === []) {
            throw Failure::field('', 'required', 'Give at least one of ' . SpamPolicy::FIELDS . '.');
        }
        return $this->db->transaction(function () use ($actor, $tenant, $version, $body): SpamPolicy {
            $row = $this->db->row('SELECT * FROM mail_spam_policies WHERE tenant_id = ? FOR UPDATE', [$tenant->id]);
            $current = SpamPolicy::fromRow($row);
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The spam policy changed since version $version; it is at version {$current->version}. Load it again.");
            }
            $want = SpamPolicy::parse($body, $current);
            if ($want['dmarc_reports'] && !$current->dmarcReports && !$this->canSendReports($tenant->id)) {
                throw Failure::conflict('sending_not_set_up', self::NO_SENDING);
            }
            $thresholds = ['tag' => $want['tag'], 'quarantine' => $want['quarantine'], 'reject' => $want['reject']];
            $virus = array_intersect_key($want, SpamPolicy::VIRUS);
            if ($current->toInternal() === $thresholds && $current->dmarcReports === $want['dmarc_reports']
                && $current->quarantineDigest === $want['quarantine_digest'] && $current->virus() === $virus
                && $current->subjectTag === $want['subject_tag'] && $current->custom) {
                return $current;
            }
            $now = $this->db->now();
            $set = ['tag_score' => $want['tag'], 'quarantine_score' => $want['quarantine'], 'reject_score' => $want['reject'], 'subject_tag' => $want['subject_tag'],
                'dmarc_reports' => $want['dmarc_reports'] ? 1 : 0, 'quarantine_digest' => $want['quarantine_digest'],
                'virus_scan' => $want['virus_scan'], 'virus_action' => $want['virus_action'], 'virus_unscanned' => $want['virus_unscanned'], 'virus_outbound' => $want['virus_outbound'],
                'version' => $version + 1, 'updated_at' => $now, 'updated_by_label' => $actor->labelIn($tenant->id)];
            if ($row === null) {
                $this->db->insert('mail_spam_policies', ['tenant_id' => $tenant->id] + $set);
            } else {
                $this->db->execute(
                    'UPDATE mail_spam_policies SET tag_score = ?, quarantine_score = ?, reject_score = ?, subject_tag = ?, dmarc_reports = ?, quarantine_digest = ?,'
                    . ' virus_scan = ?, virus_action = ?, virus_unscanned = ?, virus_outbound = ?, version = ?, updated_at = ?, updated_by_label = ? WHERE tenant_id = ?',
                    [...array_values($set), $tenant->id],
                );
            }
            $points = static fn (array $t): array => array_map(SpamPolicy::points(...), $t);
            $detail = ['before' => $points($current->toInternal()), 'after' => $points($thresholds)];
            if ($current->dmarcReports !== $want['dmarc_reports']) {
                // mail to third parties in the tenant's name starts or stops: said in the audit trail on its own
                $detail['dmarc_reports'] = ['before' => $current->dmarcReports, 'after' => $want['dmarc_reports']];
            }
            if ($current->quarantineDigest !== $want['quarantine_digest']) {
                $detail['quarantine_digest'] = ['before' => $current->quarantineDigest, 'after' => $want['quarantine_digest']];
            }
            if ($current->subjectTag !== $want['subject_tag']) {
                // #1555: the subject of the tenant's tagged mail changes from now on
                $detail['subject_tag'] = ['before' => $current->subjectTag, 'after' => $want['subject_tag']];
            }
            if ($current->virus() !== $virus) {
                $changed = array_diff_assoc($virus, $current->virus());
                $detail['virus'] = ['before' => array_intersect_key($current->virus(), $changed), 'after' => $changed];
            }
            // The DMARC report switch, the digest setting and the virus settings, changed on their own, are their own
            // actions in the log (QA "looked odd" list); a change of the thresholds, alone or with them, stays spam_policy.updated.
            $action = match (true) {
                $detail['before'] !== $detail['after'] => 'spam_policy.updated',
                array_keys($detail) === ['before', 'after', 'dmarc_reports'] => $want['dmarc_reports'] ? 'spam_policy.dmarc_reports_on' : 'spam_policy.dmarc_reports_off',
                array_keys($detail) === ['before', 'after', 'quarantine_digest'] => 'spam_policy.digest_changed',
                array_keys($detail) === ['before', 'after', 'virus'] => 'spam_policy.virus_changed',
                default => 'spam_policy.updated',
            };
            $this->audit->record($actor, $tenant->id, $action, 'tenant', $tenant->publicId, $detail);
            return $this->forTenant($tenant->id);
        });
    }

    /**
     * Whether DMARC reports could go out for the tenant (work item #709, decided under the owner's delegation): they
     * are sent through its own Amazon SES from one of its verified sending domains (DmarcReportService), so turning
     * them on needs one. Turning them off, or leaving them on, is always allowed.
     */
    public function canSendReports(int $tenantId): bool
    {
        return $this->db->value("SELECT 1 FROM sending_domains WHERE tenant_id = ? AND deleted_at IS NULL AND state = 'verified' LIMIT 1", [$tenantId]) !== null;
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }
}
