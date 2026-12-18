<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

/**
 * A webhook target that cannot be reached safely, or a request that failed with a reason to show. Copied from
 * HeySender (Integrations/Webhooks/SsrfException, commit 8e7b90f).
 */
final class SsrfException extends \RuntimeException
{
    public function __construct(string $message, public readonly ?int $status = null, public readonly ?int $latencyMs = null)
    {
        parent::__construct($message);
    }
}
