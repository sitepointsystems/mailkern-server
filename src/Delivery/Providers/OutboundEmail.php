<?php

declare(strict_types=1);

namespace Mailkern\Delivery\Providers;

/**
 * A fully rendered message ready for the wire: raw MIME plus the envelope and correlation tags.
 * Copied from HeySender (Delivery/Providers/OutboundEmail, commit 8e7b90f): the namespace, and the tenant for
 * the workspace.
 */
final readonly class OutboundEmail
{
    /** @param array<string, string> $tags */
    public function __construct(
        public string $messagePublicId,
        public string $tenantPublicId,
        public string $fromEmail,
        public string $toEmail,
        public string $rawMime,
        public array $tags = [],
    ) {
    }
}
