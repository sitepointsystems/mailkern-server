<?php

declare(strict_types=1);

namespace Mailkern\Suppressions;

use Mailkern\Tenancy\Actor;

/**
 * The suppression list as the sending path sees it (docs/PLAN.md section 8, replacing HeySender's
 * Audience\SuppressionService). Slice 7's dispatcher asks activeReasons() before each send, inside its own
 * transaction, with the recipient's hash; slice 8's feedback adds bounces and complaints with add().
 *
 * Addresses are per tenant: one tenant's suppression never stops another tenant's mail.
 */
interface SuppressionList
{
    /** The lookup hash of an address (canonicalised first), or null when it is not an address. */
    public function hashOf(string $email): ?string;

    /**
     * Why the address is suppressed in the tenant: an empty list when it is not. A plain read that joins
     * the caller's transaction.
     *
     * @return list<string> values of Suppression::REASONS
     */
    public function activeReasons(int $tenantId, string $emailHash): array;

    /**
     * Suppress an address in the tenant. A new address is added; an address already suppressed for a weaker
     * reason gets the stronger one; otherwise nothing changes. Audited, with $actor (Actor::system() for
     * feedback). Joins the caller's transaction when there is one.
     *
     * @throws \InvalidArgumentException when the address, reason or source is not valid
     */
    public function add(int $tenantId, string $email, string $reason, string $source, Actor $actor, string $note = ''): SuppressionAdded;
}
