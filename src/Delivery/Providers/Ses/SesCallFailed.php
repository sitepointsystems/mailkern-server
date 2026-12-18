<?php

declare(strict_types=1);

namespace Mailkern\Delivery\Providers\Ses;

/**
 * An AWS call that did not succeed: AWS's error code and message, the HTTP status, and whether AWS was
 * reached at all. The fields are the ones HeySender's SesProvider read from the SDK's AwsException, so its
 * error mapping is kept as it was.
 */
final class SesCallFailed extends \RuntimeException
{
    public function __construct(
        public readonly string $awsCode,
        string $message,
        public readonly int $httpStatus = 0,
        public readonly bool $connectionError = false,
        public readonly ?string $requestId = null,
        ?\Throwable $previous = null,
    ) {
        parent::__construct($message, 0, $previous);
    }

    public function timedOut(): bool
    {
        return $this->connectionError && (str_contains($this->getMessage(), 'cURL error 28') || stripos($this->getMessage(), 'timed out') !== false);
    }
}
