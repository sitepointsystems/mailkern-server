<?php

declare(strict_types=1);

namespace Mailkern\Domains\Dns;

/**
 * The DNS resolver of the test environment (APP_ENV=test) unless a test puts a fake in its place: every
 * lookup fails as if DNS gave no answer, so a test that forgot its fake never queries a real name server.
 */
final class NoLiveDnsResolver implements DnsResolver
{
    public const string MESSAGE = 'Live DNS lookups are switched off in the test environment.';

    public function lookup(string $name, string $type): array
    {
        throw new DnsLookupFailed(self::MESSAGE);
    }
}
