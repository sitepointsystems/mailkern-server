<?php

declare(strict_types=1);

namespace Mailkern\Delivery\Providers;

/**
 * Normalized outcome of one provider send call. Diagnostics are redacted before they get here.
 * Copied from HeySender (Delivery/Providers/SendResult).
 */
final readonly class SendResult
{
    private function __construct(
        public bool $accepted,
        public ?string $providerMessageId,
        public ?ErrorCategory $errorCategory,
        public ?int $retryAfterSeconds,
        public ?string $requestId,
        public string $diagnostic,
    ) {
    }

    public static function accepted(string $providerMessageId, ?string $requestId = null): self
    {
        return new self(true, $providerMessageId, null, null, $requestId, '');
    }

    public static function failed(ErrorCategory $category, string $diagnostic, ?int $retryAfterSeconds = null, ?string $requestId = null): self
    {
        return new self(false, null, $category, $retryAfterSeconds, $requestId, mb_substr($diagnostic, 0, 1000));
    }

    public function retryable(): bool
    {
        return !$this->accepted && $this->errorCategory !== null && $this->errorCategory->retryable();
    }
}
