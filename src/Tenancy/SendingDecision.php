<?php

declare(strict_types=1);

namespace Mailkern\Tenancy;

/** The answer of SendingPolicy: allowed, or refused with a reason code and, where it helps, the words to show. */
final readonly class SendingDecision
{
    public const string TENANT_DELETED = 'tenant_deleted';
    public const string TENANT_SUSPENDED = 'tenant_suspended';
    public const string DAILY_LIMIT_REACHED = 'daily_limit_reached';

    public function __construct(public bool $allowed, public ?string $reason, public ?string $text = null)
    {
    }

    /** @return array{allowed: bool, reason: ?string} */
    public function toApi(): array
    {
        return ['allowed' => $this->allowed, 'reason' => $this->reason];
    }
}
