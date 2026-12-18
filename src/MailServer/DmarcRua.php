<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Shared\Email;

/**
 * Where a domain wants its DMARC aggregate reports (M5.6): the rua tag of its policy record (RFC 9989 section 4.7,
 * RFC 9990 section 3), read when the report is sent, not from the trace, which holds no address.
 *
 * Only mailto URIs count, each with an optional size limit ("mailto:reports@example.com!10m"); others (https, an
 * address that is not one) are passed over. At most MAX_URIS addresses are used, the first ones. A TXT value that is
 * not one DMARC record, or is longer than MAX_RECORD, gives none. Never throws: it reads what any DNS answer says.
 */
final class DmarcRua
{
    /** The addresses one report goes to, at most. */
    public const int MAX_URIS = 2;
    /** Longer TXT values are not records we read, as in mk-mail's parser (dmarc.MaxRecord). */
    public const int MAX_RECORD = 4096;
    private const int MAX_TAGS = 32;
    private const array UNITS = ['' => 1, 'k' => 1024, 'm' => 1048576, 'g' => 1073741824, 't' => 1099511627776];

    /**
     * The policy record among the TXT values of _dmarc.<domain>: exactly one value starting with v=DMARC1, or null.
     *
     * @param list<string> $txts
     */
    public static function record(array $txts): ?string
    {
        $found = [];
        foreach ($txts as $t) {
            [$first] = explode(';', $t, 2);
            $parts = explode('=', $first, 2);
            if (count($parts) === 2 && trim($parts[0]) === 'v' && trim($parts[1]) === 'DMARC1') {
                $found[] = $t;
            }
        }
        return count($found) === 1 ? $found[0] : null;
    }

    /**
     * The mailto destinations of a record's rua tag, in order, without repeats, at most MAX_URIS.
     *
     * @return list<array{address: string, max_bytes: ?int}> max_bytes null without a limit
     */
    public static function parse(string $record): array
    {
        if (strlen($record) > self::MAX_RECORD || self::record([$record]) === null) {
            return [];
        }
        $parts = explode(';', $record);
        if (count($parts) > self::MAX_TAGS + 1) {
            return [];
        }
        $rua = null;
        $seen = [];
        foreach ($parts as $part) {
            $part = trim($part, " \t\r\n");
            if ($part === '') {
                continue;
            }
            $kv = explode('=', $part, 2);
            if (count($kv) !== 2) {
                return []; // a tag list we cannot read: the record counts as not published (mk-mail reads it so too)
            }
            $name = strtolower(trim($kv[0], " \t"));
            if ($name === '' || isset($seen[$name])) {
                return [];
            }
            $seen[$name] = true;
            if ($name === 'rua') {
                $rua = trim($kv[1], " \t");
            }
        }
        if ($rua === null || $rua === '') {
            return [];
        }
        $out = [];
        foreach (explode(',', $rua) as $uri) {
            $d = self::destination(trim($uri, " \t"));
            if ($d === null || in_array($d['address'], array_column($out, 'address'), true)) {
                continue;
            }
            $out[] = $d;
            if (count($out) === self::MAX_URIS) {
                break;
            }
        }
        return $out;
    }

    /** @return array{address: string, max_bytes: ?int}|null */
    private static function destination(string $uri): ?array
    {
        if (strncasecmp($uri, 'mailto:', 7) !== 0) {
            return null;
        }
        $rest = substr($uri, 7);
        $max = null;
        $bang = strrpos($rest, '!');
        if ($bang !== false) {
            if (preg_match('/^([0-9]{1,12})([kmgt]?)$/i', substr($rest, $bang + 1), $m) !== 1) {
                return null;
            }
            $bytes = (float) $m[1] * self::UNITS[strtolower($m[2])];
            $max = $bytes >= (float) PHP_INT_MAX ? PHP_INT_MAX : (int) $bytes;
            $rest = substr($rest, 0, $bang);
        }
        if (str_contains($rest, '?')) {
            return null; // hfields (a subject, a body, more recipients) are not ours to follow
        }
        $address = Email::canonical(rawurldecode($rest));
        if ($address === null || preg_match('/[\x00-\x20,;<>"\\\\]/', $address) === 1) {
            return null;
        }
        return ['address' => $address, 'max_bytes' => $max];
    }

    /**
     * Whether a report about policyDomain may go to an address at destDomain without asking destDomain first
     * (RFC 9990 section 4, external destinations): the same domain, or one under the other. Without a Public Suffix
     * List (decision D5) this is stricter than the Organizational Domain: any other domain is verified.
     */
    public static function internal(string $policyDomain, string $destDomain): bool
    {
        $p = strtolower(rtrim($policyDomain, '.'));
        $d = strtolower(rtrim($destDomain, '.'));
        return $p === $d || str_ends_with($p, '.' . $d) || str_ends_with($d, '.' . $p);
    }

    /** The name an external destination publishes to accept a domain's reports: <policy>._report._dmarc.<dest>. */
    public static function verificationName(string $policyDomain, string $destDomain): string
    {
        return strtolower(rtrim($policyDomain, '.')) . '._report._dmarc.' . strtolower(rtrim($destDomain, '.'));
    }

    /**
     * Whether the TXT values at the verification name accept the reports: a record starting with v=DMARC1 (its other
     * tags, such as a rua that redirects, are not followed).
     *
     * @param list<string> $txts
     */
    public static function accepts(array $txts): bool
    {
        foreach ($txts as $t) {
            [$first] = explode(';', $t, 2);
            $parts = explode('=', $first, 2);
            if (count($parts) === 2 && trim($parts[0]) === 'v' && trim($parts[1]) === 'DMARC1') {
                return true;
            }
        }
        return false;
    }
}
