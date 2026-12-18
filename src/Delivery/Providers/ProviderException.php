<?php

declare(strict_types=1);

namespace Mailkern\Delivery\Providers;

/**
 * A provider management call failed. The message is safe to show to the customer.
 * Copied from HeySender (Delivery/Providers/ProviderException).
 */
final class ProviderException extends \RuntimeException
{
    public function __construct(string $message, public readonly ErrorCategory $category, ?\Throwable $previous = null)
    {
        parent::__construct($message, 0, $previous);
    }
}
