<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Domains\Dns\DnsLookupFailed;
use Mailkern\Domains\Dns\DnsResolver;

/**
 * DNS for one server lookup of a linked account (work item #1840): no question is asked once the lookup's time is up,
 * so a domain whose name servers do not answer cannot hold the request, and the same question is asked once (the IMAP
 * and the SMTP server are often one host).
 */
final class LookupDns implements DnsResolver
{
    /** @var array<string, list<string>|DnsLookupFailed> */
    private array $known = [];

    /** @param \Closure(): float $left the seconds left of the lookup */
    public function __construct(private readonly DnsResolver $dns, private readonly \Closure $left)
    {
    }

    public function lookup(string $name, string $type): array
    {
        $key = "$type $name";
        if (!isset($this->known[$key])) {
            if (($this->left)() <= 0) {
                throw new DnsLookupFailed("The lookup of $type $name was not made: the time is up.");
            }
            try {
                $this->known[$key] = $this->dns->lookup($name, $type);
            } catch (DnsLookupFailed $e) {
                $this->known[$key] = $e;
            }
        }
        $known = $this->known[$key];
        return $known instanceof DnsLookupFailed ? throw $known : $known;
    }
}
