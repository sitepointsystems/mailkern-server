<?php

declare(strict_types=1);

namespace Mailkern\Feedback;

use Mailkern\Db\Connection;
use Mailkern\Messages\MessageRepository;
use Mailkern\Suppressions\SuppressionAdded;
use Mailkern\Suppressions\SuppressionList;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\TenantRepository;

/**
 * Work item #291: an address that keeps bouncing temporarily is suppressed. SES reports a soft bounce only after
 * it gave up retrying a message, so one is a bad day; the same address doing it on bounce_days different UTC days
 * within within_days (the tenant's rule, Tenant::effectiveSoftBounces), with no delivery to it in between, is a
 * mailbox that will not take mail. It is suppressed in the tenant with reason soft_bounced and source feedback,
 * through the SuppressionList, so the strength rule and the audit event are the same as for a hard bounce.
 *
 * Counted per tenant only (a child's addresses are its own, as are its parent's), from the ledger's soft bounce
 * events by the time SES gives, and only those after the last delivery to the address and after the last time
 * a suppression of it was released: a person who released an address gets a fresh count, not a suppression on
 * the next bounce. Runs in FeedbackProcessor's transaction, right after the event is recorded.
 */
final class SoftBounceRule
{
    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly MessageRepository $messages,
        private readonly SuppressionList $suppressions,
    ) {
    }

    /** The suppression when this soft bounce completes the rule; null when it does not (or the address is gone). */
    public function apply(int $messageId, int $tenantId, \DateTimeImmutable $occurredAt): ?SuppressionAdded
    {
        $tenant = $this->tenants->byId($tenantId);
        $message = $this->messages->byId($messageId);
        if ($tenant === null || $message === null || $message->toEmail === null) {
            return null;
        }
        $rule = $tenant->effectiveSoftBounces();
        $hash = (string) $this->db->value('SELECT to_email_hash FROM messages WHERE id = ?', [$messageId]);
        $days = $this->bounceDays($tenantId, $hash, $this->db->format($occurredAt->modify('-' . $rule['within_days'] . ' days')));
        if ($days < $rule['bounce_days']) {
            return null;
        }
        $note = sprintf('Soft bounces on %d different days within %d days, with no delivery in between; the last for %s.', $days, $rule['within_days'], $message->publicId);
        return $this->suppressions->add($tenantId, $message->toEmail, 'soft_bounced', 'feedback', Actor::system(), $note);
    }

    /** Different UTC days on which the address soft-bounced since $since, after its last delivery and release. */
    public function bounceDays(int $tenantId, string $emailHash, string $since): int
    {
        return (int) $this->db->value(
            'SELECT COUNT(DISTINCT DATE(e.occurred_at)) FROM delivery_events e JOIN messages m ON m.id = e.message_id'
            . " WHERE m.tenant_id = ? AND m.to_email_hash = ? AND e.tenant_id = ? AND e.type = 'soft_bounce' AND e.occurred_at >= ?"
            . ' AND e.occurred_at > COALESCE((SELECT MAX(d.occurred_at) FROM delivery_events d JOIN messages dm ON dm.id = d.message_id'
            . "   WHERE dm.tenant_id = ? AND dm.to_email_hash = ? AND d.tenant_id = ? AND d.type = 'delivered'), '1000-01-01')"
            . " AND e.occurred_at > COALESCE((SELECT MAX(s.deleted_at) FROM suppressions s WHERE s.tenant_id = ? AND s.email_hash = ?), '1000-01-01')",
            [$tenantId, $emailHash, $tenantId, $since, $tenantId, $emailHash, $tenantId, $tenantId, $emailHash],
        );
    }
}
