<?php

declare(strict_types=1);

namespace Mailkern\Domains\Dns;

/**
 * DnsResolver on PHP's dns_get_record, through the system resolver of the container. HeySender's tracking
 * domain probe does its lookups the same way. dns_get_record returns false when the lookup failed and an
 * empty array when the name has no record of that type; the first is DnsLookupFailed, the second "none".
 */
final class DnsGetRecordResolver implements DnsResolver
{
    public function lookup(string $name, string $type): array
    {
        $constant = match ($type) {
            'CNAME' => DNS_CNAME,
            'MX' => DNS_MX,
            'TXT' => DNS_TXT,
            'A' => DNS_A,
            'AAAA' => DNS_AAAA,
            'SRV' => DNS_SRV,
            default => throw new \InvalidArgumentException("Unknown record type '$type'."),
        };
        $records = @dns_get_record($name, $constant);
        if ($records === false) {
            throw new DnsLookupFailed("The DNS lookup of $type $name got no answer.");
        }
        $values = [];
        foreach ($records as $record) {
            $value = match ($type) {
                'CNAME' => self::host((string) ($record['target'] ?? '')),
                'MX' => ((int) ($record['pri'] ?? 0)) . ' ' . self::host((string) ($record['target'] ?? '')),
                'TXT' => isset($record['entries']) && is_array($record['entries']) ? implode('', array_map('strval', $record['entries'])) : (string) ($record['txt'] ?? ''),
                'A' => (string) ($record['ip'] ?? ''),
                'AAAA' => (string) ($record['ipv6'] ?? ''),
                // the root as target ("service not offered", RFC 2782) comes back empty: kept as "."
                'SRV' => ((int) ($record['pri'] ?? 0)) . ' ' . ((int) ($record['weight'] ?? 0)) . ' ' . ((int) ($record['port'] ?? 0)) . ' ' . (self::host((string) ($record['target'] ?? '')) ?: '.'),
            };
            if ($value !== '' && $value !== '0 ') {
                $values[] = $value;
            }
        }
        return array_values(array_unique($values));
    }

    private static function host(string $host): string
    {
        return strtolower(rtrim($host, '.'));
    }
}
