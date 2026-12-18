<?php

declare(strict_types=1);

namespace Mailkern\MailServer\DomainConnect;

/** Why Domain Connect cannot be used for a domain now, as a code for the API and a sentence for people. */
final class DomainConnectUnavailable extends \RuntimeException
{
    public const array REASONS = ['not_configured', 'no_provider', 'provider_unreachable', 'sync_not_offered', 'template_not_supported', 'nothing_to_apply'];

    public function __construct(public readonly string $reason, string $detail, public readonly ?DnsProvider $provider = null)
    {
        parent::__construct($detail);
    }
}
