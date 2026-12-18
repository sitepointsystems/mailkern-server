<?php

declare(strict_types=1);

namespace Mailkern\Delivery\Providers;

/**
 * Why a provider call did not end in acceptance. Drives retry policy and what the customer is told.
 * Copied from HeySender (Delivery/Providers/ErrorCategory).
 */
enum ErrorCategory: string
{
    case Throttled = 'throttled';
    case Quota = 'quota';
    case InvalidRecipient = 'invalid_recipient';
    case Auth = 'auth';
    case Config = 'config';
    case Transient = 'transient';
    case Permanent = 'permanent';
    case Timeout = 'timeout';

    public function retryable(): bool
    {
        return match ($this) {
            self::Throttled, self::Quota, self::Transient, self::Timeout => true,
            default => false,
        };
    }
}
