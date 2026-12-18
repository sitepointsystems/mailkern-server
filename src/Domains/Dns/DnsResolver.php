<?php

declare(strict_types=1);

namespace Mailkern\Domains\Dns;

/**
 * Looks up the records Mailkern checks. Values come back normalized, so they can be compared with what
 * Mailkern expects: lower-case host names without the trailing dot; MX as "<priority> <host>"; each TXT
 * record as one string (its parts joined, as DNS servers split long strings); A and AAAA as the address
 * (slice 9: the webhook SSRF guard resolves an endpoint's host through here); SRV as
 * "<priority> <weight> <port> <target>", with "." as the target that says the service is not offered (M5.7).
 *
 * The real one is DnsGetRecordResolver (PHP's dns_get_record). The test environment gets
 * NoLiveDnsResolver, which refuses every lookup; tests use Tests\Fakes\FakeDnsResolver.
 */
interface DnsResolver
{
    public const array TYPES = ['CNAME', 'MX', 'TXT', 'A', 'AAAA', 'SRV'];

    /**
     * @param 'CNAME'|'MX'|'TXT'|'A'|'AAAA'|'SRV' $type
     * @return list<string> the values found; an empty list when the name has no such record
     * @throws DnsLookupFailed when the lookup itself failed (no answer, a timeout), so nothing is known
     */
    public function lookup(string $name, string $type): array;
}
