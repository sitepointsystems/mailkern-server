<?php

declare(strict_types=1);

namespace Mailkern\MailServer\DomainConnect;

/** A DNS provider found by Domain Connect discovery, for one zone, with the URLs of its settings. */
final readonly class DnsProvider
{
    public function __construct(
        /** The zone (the domain the provider holds) and the mail domain's labels below it, "" at the zone itself. */
        public string $zone,
        public string $host,
        public string $id,
        public string $name,
        public ?string $urlSyncUx,
        public string $urlApi,
    ) {
    }
}
