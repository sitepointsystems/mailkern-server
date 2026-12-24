<?php

declare(strict_types=1);

namespace Mailkern\Tenancy;

use Mailkern\Tenants\Tenant;

/**
 * Whether a tenant may send. A pure rule over the tenant's state, kept in one place so every later
 * sending path (campaigns, transactional mail, workers) asks the same question:
 *
 * - a deleted tenant sends nothing;
 * - a suspended tenant sends nothing; its members can still sign in, read and manage;
 * - a child tenant (slice 12) inherits its parent: under a deleted parent it is deleted, under a suspended
 *   parent it sends nothing, with the same reasons, while its own status stays as it was. Its mail is held,
 *   not dropped, and goes out once the parent is active again;
 * - the one exception is the expiry notice (#1779): the mail server's notice to a sender whose mail waited past its
 *   deadline goes out for a suspended tenant, or one under a suspended parent, too. Never for a deleted one, and the
 *   daily limit covers it as any message. $expiryNotice is the mark on the message (messages.expiry_notice), which
 *   only MessageService::sendBounce sets;
 * - a tenant at its daily message limit (slice 10, tenants.limits) sends nothing more that UTC day. Its mail
 *   is still taken and kept queued, held with the reason, and goes out the next day or once the limit is
 *   raised: a limit defers, it never drops. A parent's limit covers the parent and its children together; a
 *   child's own limit covers the child. So submitting asks for() and the dispatcher asks forDispatch().
 */
final class SendingPolicy
{
    /** How the reason of a message held by the daily limit begins (messages.last_error), so it can be counted. */
    public const string DAILY_LIMIT_HELD = 'Held: the tenant\'s daily limit is reached';

    public static function for(Tenant $tenant, bool $expiryNotice = false): SendingDecision
    {
        if ($tenant->isInactive()) {
            return new SendingDecision(false, SendingDecision::TENANT_DELETED);
        }
        if (!$expiryNotice && ($tenant->status === 'suspended' || $tenant->parentStatus === 'suspended')) {
            return new SendingDecision(false, SendingDecision::TENANT_SUSPENDED);
        }
        return new SendingDecision(true, null);
    }

    /**
     * Whether one more message may go to SES now. $usedToday: the tenant's own use this UTC day (messages SES
     * accepted plus those handed to SES whose answer is not known yet). For a child, $parentLimit and
     * $familyUsed are its parent's limit and the use of the parent and all its children together; for a
     * top-level tenant, its own limit covers $familyUsed (itself and its children).
     */
    public static function forDispatch(Tenant $tenant, int $usedToday, ?int $parentLimit = null, ?int $familyUsed = null, bool $expiryNotice = false): SendingDecision
    {
        $decision = self::for($tenant, $expiryNotice);
        if (!$decision->allowed) {
            return $decision;
        }
        $limit = $tenant->dailyMessageLimit();
        $counted = $tenant->isChild() ? $usedToday : ($familyUsed ?? $usedToday);
        if ($limit !== null && $counted >= $limit) {
            return new SendingDecision(false, SendingDecision::DAILY_LIMIT_REACHED, sprintf(
                self::DAILY_LIMIT_HELD . ' (%s of %s messages today, UTC). It is sent from 00:00 UTC, or sooner if the limit is raised.',
                number_format($counted),
                number_format($limit),
            ));
        }
        if ($tenant->isChild() && $parentLimit !== null && ($familyUsed ?? $usedToday) >= $parentLimit) {
            // The limit above the child: no numbers, which would be another tenant's.
            return new SendingDecision(false, SendingDecision::DAILY_LIMIT_REACHED, self::DAILY_LIMIT_HELD . '. It is sent from 00:00 UTC, or sooner if the limit is raised.');
        }
        return $decision;
    }
}
