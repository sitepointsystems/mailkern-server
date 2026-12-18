<?php

declare(strict_types=1);

namespace Mailkern\Domains;

/**
 * The DNS records a sending domain needs, and whether what DNS answered matches them.
 *
 * The records are HeySender's (Delivery/Connections/ConnectionService::dnsRecords), with a purpose and a
 * "required" flag added:
 *  - DKIM: one CNAME per token SES minted, <token>._domainkey.<domain> -> <token>.dkim.amazonses.com.
 *    Required: the domain is verified only when SES and DNS both see them.
 *  - MAIL FROM: an MX to SES's feedback host in the connection's region and an SPF TXT on the MAIL FROM
 *    domain, so bounces come back to SES and SPF aligns with the From domain. Not required for sending:
 *    SES uses its own MAIL FROM until they are found (BehaviorOnMxFailure USE_DEFAULT_VALUE).
 *  - DMARC: a TXT at _dmarc.<domain>, p=none to start with. Advised, not required; any DMARC record the
 *    tenant already has counts as found, whatever its policy.
 */
final class DnsRecords
{
    public const array PURPOSES = ['dkim', 'mail_from_mx', 'mail_from_spf', 'dmarc'];

    public const array LABELS = [
        'dkim' => 'DKIM signing',
        'mail_from_mx' => 'MAIL FROM: bounces come back here',
        'mail_from_spf' => 'MAIL FROM: SPF that aligns with your domain',
        'dmarc' => 'DMARC policy (start with p=none, tighten later)',
    ];

    public const array STATUSES = ['pending', 'found', 'missing', 'mismatch'];

    /**
     * @param list<string> $dkimTokens
     * @return list<array{purpose: string, type: string, name: string, value: string, required: bool}>
     */
    public static function expected(string $domain, array $dkimTokens, ?string $mailFromDomain, string $region): array
    {
        $records = [];
        foreach ($dkimTokens as $token) {
            $records[] = ['purpose' => 'dkim', 'type' => 'CNAME', 'name' => $token . '._domainkey.' . $domain, 'value' => $token . '.dkim.amazonses.com', 'required' => true];
        }
        if ($mailFromDomain !== null && $mailFromDomain !== '') {
            $records[] = ['purpose' => 'mail_from_mx', 'type' => 'MX', 'name' => $mailFromDomain, 'value' => '10 feedback-smtp.' . $region . '.amazonses.com', 'required' => false];
            $records[] = ['purpose' => 'mail_from_spf', 'type' => 'TXT', 'name' => $mailFromDomain, 'value' => 'v=spf1 include:amazonses.com ~all', 'required' => false];
        }
        $records[] = ['purpose' => 'dmarc', 'type' => 'TXT', 'name' => '_dmarc.' . $domain, 'value' => 'v=DMARC1; p=none; rua=mailto:dmarc@' . $domain, 'required' => false];
        return $records;
    }

    /**
     * What DNS answered for one record, judged against what is expected.
     *
     * @param list<string> $seen normalized values (DnsResolver)
     * @return array{status: string, seen: ?string}
     */
    public static function judge(string $purpose, string $expected, array $seen): array
    {
        $shown = $seen === [] ? null : mb_substr(implode(' | ', $seen), 0, 1000);
        switch ($purpose) {
            case 'dkim':
                $found = in_array(strtolower(rtrim($expected, '.')), array_map(static fn (string $v): string => strtolower(rtrim($v, '.')), $seen), true);
                break;
            case 'mail_from_mx':
                $host = strtolower(self::mxHost($expected));
                $found = in_array($host, array_map(static fn (string $v): string => strtolower(self::mxHost($v)), $seen), true);
                break;
            case 'mail_from_spf':
                $spf = array_values(array_filter($seen, static fn (string $v): bool => str_starts_with(strtolower(trim($v)), 'v=spf1')));
                $shown = $spf === [] ? $shown : implode(' | ', $spf);
                if ($spf === []) {
                    return ['status' => $seen === [] ? 'missing' : 'mismatch', 'seen' => $shown];
                }
                $found = count($spf) === 1 && preg_match('/(^|\s)include:amazonses\.com(\s|$)/i', $spf[0]) === 1;
                break;
            case 'dmarc':
                $dmarc = array_values(array_filter($seen, static fn (string $v): bool => str_starts_with(strtolower(trim($v)), 'v=dmarc1')));
                return $dmarc === [] ? ['status' => $seen === [] ? 'missing' : 'mismatch', 'seen' => $shown] : ['status' => 'found', 'seen' => implode(' | ', $dmarc)];
            default:
                throw new \InvalidArgumentException("Unknown record purpose '$purpose'.");
        }
        if ($found) {
            return ['status' => 'found', 'seen' => $shown];
        }
        return ['status' => $seen === [] ? 'missing' : 'mismatch', 'seen' => $shown];
    }

    private static function mxHost(string $value): string
    {
        $parts = preg_split('/\s+/', trim($value)) ?: [];
        return rtrim((string) end($parts), '.');
    }
}
