<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\Connection;
use Mailkern\Domains\Dns\DnsLookupFailed;
use Mailkern\Domains\Dns\DnsResolver;
use Mailkern\Kernel\Time;

/**
 * The MX, SPF and DMARC records of a mail domain (M2.7, work item #433; docs/MAILSERVER.md section 6, "DNS records
 * generated per domain"), shown on the domain page next to its DKIM records (DkimKeys) and checked with them.
 *
 * - **MX** `<domain> MX 10 <MAILSERVER_MX_HOST>.`, so mail from outside reaches the mail server. Shown only when the
 *   setting names the mail server's host; found when one of the domain's MX records points there.
 * - **SPF** at the domain: `v=spf1 include:amazonses.com -all`, because a mailbox's mail goes out through SES
 *   (decision D7). A name may have only one SPF record (RFC 7208 3.2), so when the tenant has one, the value to publish
 *   is theirs with `include:amazonses.com` added; found when their one record includes it. Two SPF records are a
 *   mismatch, and so is a merged record that would need more than 10 DNS lookups (RFC 7208 4.6.4).
 * - **DMARC** at `_dmarc.<domain>`: `v=DMARC1; p=none; rua=mailto:dmarc@<domain>` to start with, the value the
 *   sending domain page advises too. Any one DMARC record with a policy counts as found: the tenant chooses the policy,
 *   we advise moving from none to quarantine once the reports are clean. Two records are a mismatch (RFC 7489 6.6.3).
 * - **SRV** for client set-up (M5.7, work item #450; RFC 6186, RFC 8314): `_submissions._tcp`, `_imaps._tcp` and
 *   `_pop3s._tcp` at the domain, each `0 1 <port> <MAILSERVER_CLIENT_HOST>.` on the implicit TLS ports 465, 993 and
 *   995, so a client that reads them finds the server from the address alone. Shown only when the setting names the
 *   clients' host; found when one of the name's SRV records points there on that port. They are **optional**
 *   (`required` false): a missing one does not make the domain incomplete. `_pop3s._tcp` only where the installation
 *   serves POP3, the same condition under which autoconfig offers it (work item #708). Autoconfig and Autodiscover come with their
 *   endpoint in M8, on the platform's own host, so no tenant domain needs a record or a certificate for them.
 * - **SRV and TXT for calendars and contacts** (work item #728; RFC 6764 sections 3 and 4): `_caldavs._tcp` and
 *   `_carddavs._tcp` at the domain, each `0 1 443 <MAILSERVER_CLIENT_HOST>.` (the proxy serves CalDAV and CardDAV on
 *   443), and a TXT record at the same name, `path=/dav/`, the context path where both start (one principal for
 *   both). iOS, macOS, DAVx5 and Thunderbird read them when a person types only the address: the SRV finds the host,
 *   the TXT spares the /.well-known redirect. Shown only for the service whose listener is on; optional, like the
 *   mail SRV records.
 *
 * A check keeps what DNS showed per record (mail_domain_records); a lookup that gets no answer leaves the record as it
 * was. Everything DNS showed is outside text: it is cut to 1000 characters and stripped of control characters.
 */
final class MailDomainRecords
{
    public const array PURPOSES = ['mx', 'spf', 'dmarc', 'srv_submissions', 'srv_imaps', 'srv_pop3s', 'srv_caldavs', 'txt_caldavs', 'srv_carddavs', 'txt_carddavs'];
    /** The client set-up SRV records (RFC 6186, RFC 8314 section 5.1): purpose => [service label, port]. */
    public const array SRV = [
        'srv_submissions' => ['_submissions._tcp', 465],
        'srv_imaps' => ['_imaps._tcp', 993],
        'srv_pop3s' => ['_pop3s._tcp', 995],
    ];
    /**
     * The calendar and contacts records (RFC 6764): service => [SRV purpose, TXT purpose, service label]. Both on 443
     * through the proxy, both starting at the context path DAV_PATH.
     */
    public const array DAV = [
        'caldav' => ['srv_caldavs', 'txt_caldavs', '_caldavs._tcp'],
        'carddav' => ['srv_carddavs', 'txt_carddavs', '_carddavs._tcp'],
    ];
    public const int DAV_PORT = ClientSetup\ClientServers::DAV_PORT;
    /** Where CalDAV and CardDAV start on the mail host (mk-mail's /dav/, whose principal serves both). */
    public const string DAV_PATH = ClientSetup\ClientServers::DAV_PATH;
    /** Records a domain may go without and still be complete. */
    public const array OPTIONAL = ['srv_submissions', 'srv_imaps', 'srv_pop3s', 'srv_caldavs', 'txt_caldavs', 'srv_carddavs', 'txt_carddavs'];
    public const string SES_INCLUDE = 'include:amazonses.com';
    public const string DEFAULT_SPF = 'v=spf1 ' . self::SES_INCLUDE . ' -all';
    /** DNS-querying terms SPF allows per check (RFC 7208 4.6.4). */
    public const int SPF_LOOKUPS = 10;
    public const int MAX_SHOWN = 1000;

    /**
     * @param array<string, int> $ports purpose => the port clients reach from outside, where it is not the standard one
     *        of SRV (MAILSERVER_CLIENT_IMAPS_PORT, MAILSERVER_CLIENT_SUBMISSIONS_PORT; work item #515), so the SRV records
     *        say what autoconfig and Autodiscover say
     * @param list<'caldav'|'carddav'> $dav the calendar and contacts services this installation serves (their listener
     *        is on: ClientSetup\ClientPorts), whose RFC 6764 records the domain gets
     */
    public function __construct(
        private readonly Connection $db,
        private readonly ?string $mxHost,
        private readonly ?string $clientHost = null,
        private readonly array $ports = [],
        private readonly array $dav = [],
        /** Whether the installation serves POP3 (ClientSetup\ClientServers::$pop3sPort): its SRV record only then, as autoconfig. */
        private readonly bool $pop3 = true,
    ) {
    }

    /** The port an SRV record of this purpose points at. */
    public function srvPort(string $purpose): int
    {
        return $this->ports[$purpose] ?? self::SRV[$purpose][1];
    }

    /**
     * The records of a domain, as the API shows them: the value to publish and what the last check found.
     *
     * @return list<array<string, mixed>>
     */
    public function records(MailDomain $domain): array
    {
        return $this->recordsOf([$domain])[$domain->id] ?? [];
    }

    /**
     * @param list<MailDomain> $domains
     * @return array<int, list<array<string, mixed>>> mail domain id => records
     */
    public function recordsOf(array $domains): array
    {
        if ($domains === []) {
            return [];
        }
        $ids = array_map(static fn (MailDomain $d): int => $d->id, $domains);
        $stored = [];
        foreach ($this->db->rows('SELECT * FROM mail_domain_records WHERE mail_domain_id IN (' . implode(',', array_fill(0, count($ids), '?')) . ')', $ids) as $row) {
            $stored[(int) $row['mail_domain_id']][(string) $row['purpose']] = $row;
        }
        $out = [];
        foreach ($domains as $domain) {
            foreach ($this->expected($domain) as $purpose => [$type, $name, $value]) {
                $row = $stored[$domain->id][$purpose] ?? null;
                $out[$domain->id][] = [
                    'purpose' => $purpose,
                    'type' => $type,
                    'name' => $name,
                    // SPF's value depends on what DNS showed: the stored one, from the last check
                    'value' => $purpose === 'spf' && $row !== null ? (string) $row['value'] : $value,
                    'required' => !in_array($purpose, self::OPTIONAL, true),
                    'status' => $row === null ? 'pending' : (string) $row['status'],
                    'seen_value' => $row === null || $row['seen'] === null ? null : (string) $row['seen'],
                    'note' => $row === null || $row['note'] === null ? null : (string) $row['note'],
                    'checked_at' => Time::api($row === null ? null : (string) $row['checked_at']),
                ];
            }
        }
        return $out;
    }

    /**
     * Look the records up in DNS and keep what it showed.
     *
     * @return ?string why a lookup failed, or null
     */
    public function check(MailDomain $domain, DnsResolver $dns): ?string
    {
        $error = null;
        foreach ($this->expected($domain) as $purpose => [$type, $name, $value]) {
            try {
                $seen = $dns->lookup($name, $type);
            } catch (DnsLookupFailed $e) {
                $error ??= $e->getMessage();
                continue;
            }
            $judged = match ($purpose) {
                'mx' => self::judgeMx((string) $this->mxHost, $seen),
                'spf' => self::judgeSpf($seen),
                'dmarc' => self::judgeDmarc($seen),
                'txt_caldavs', 'txt_carddavs' => self::judgeDavPath($seen),
                'srv_caldavs', 'srv_carddavs' => self::judgeSrv((string) $this->clientHost, self::DAV_PORT, $seen),
                default => self::judgeSrv((string) $this->clientHost, $this->srvPort($purpose), $seen),
            };
            $this->db->execute(
                'INSERT INTO mail_domain_records (tenant_id, mail_domain_id, purpose, value, status, seen, note, checked_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)'
                . ' ON DUPLICATE KEY UPDATE value = VALUES(value), status = VALUES(status), seen = VALUES(seen), note = VALUES(note), checked_at = VALUES(checked_at)',
                [$domain->tenantId, $domain->id, $purpose, $judged['value'] ?? $value, $judged['status'], $judged['seen'], $judged['note'], $this->db->now()],
            );
        }
        return $error;
    }

    /**
     * The records the domain should have, in the order the page shows them: purpose => [type, name, value].
     *
     * @return array<string, array{0: 'MX'|'TXT'|'SRV', 1: string, 2: string}>
     */
    public function expected(MailDomain $domain): array
    {
        $records = [];
        if ($this->mxHost !== null) {
            $records['mx'] = ['MX', $domain->domain, '10 ' . $this->mxHost . '.'];
        }
        $records['spf'] = ['TXT', $domain->domain, self::DEFAULT_SPF];
        $records['dmarc'] = ['TXT', '_dmarc.' . $domain->domain, self::defaultDmarc($domain->domain)];
        if ($this->clientHost !== null) {
            foreach (self::SRV as $purpose => [$service]) {
                if ($purpose === 'srv_pop3s' && !$this->pop3) {
                    continue;
                }
                $records[$purpose] = ['SRV', $service . '.' . $domain->domain, '0 1 ' . $this->srvPort($purpose) . ' ' . $this->clientHost . '.'];
            }
            foreach (self::DAV as $service => [$srv, $txt, $label]) {
                if (in_array($service, $this->dav, true)) {
                    $records[$srv] = ['SRV', $label . '.' . $domain->domain, '0 1 ' . self::DAV_PORT . ' ' . $this->clientHost . '.'];
                    $records[$txt] = ['TXT', $label . '.' . $domain->domain, 'path=' . self::DAV_PATH];
                }
            }
        }
        return $records;
    }

    /**
     * The TXT records at a DAV service name judged for the context path (RFC 6764 section 4): one `path=` naming
     * DAV_PATH is found. Clients take the first `path=` they see, so another one beside it is a mismatch.
     *
     * @param list<string> $seen
     * @return array{status: string, seen: ?string, note: ?string}
     */
    public static function judgeDavPath(array $seen): array
    {
        $paths = [];
        foreach ($seen as $value) {
            if (preg_match('/^\s*path=(\S*)\s*$/i', self::clean($value), $m) === 1) {
                $paths[] = $m[1];
            }
        }
        if ($paths === []) {
            return ['status' => $seen === [] ? 'missing' : 'mismatch', 'seen' => self::shown($seen), 'note' => $seen === [] ? null : 'The TXT records there name no path: add the value here.'];
        }
        $shown = self::shown($seen);
        $ours = array_filter($paths, static fn (string $p): bool => $p === self::DAV_PATH || $p === rtrim(self::DAV_PATH, '/'));
        if ($ours !== [] && count($ours) === count($paths)) {
            return ['status' => 'found', 'seen' => $shown, 'note' => null];
        }
        if ($ours !== []) {
            return ['status' => 'mismatch', 'seen' => $shown, 'note' => 'More than one path is published: clients take the first they see. Keep only the value here.'];
        }
        return ['status' => 'mismatch', 'seen' => $shown, 'note' => 'The path is not where calendars and contacts start on the mail server: clients then look at /.well-known first, or find nothing.'];
    }

    /**
     * The SRV records at a service name ("<priority> <weight> <port> <target>") judged against the clients' host and
     * the service's port. Priority and weight are the tenant's to choose; a record that is not four fields is ignored.
     *
     * @param list<string> $seen
     * @return array{status: string, seen: ?string, note: ?string}
     */
    public static function judgeSrv(string $host, int $port, array $seen): array
    {
        $shown = self::shown($seen);
        $targets = [];
        foreach ($seen as $value) {
            if (preg_match('/^\d{1,5} \d{1,5} (\d{1,5}) (\S{1,255})$/', trim(self::clean($value)), $m) === 1) {
                $targets[] = [(int) $m[1], strtolower(rtrim($m[2], '.')) ?: '.'];
            }
        }
        if ($targets === []) {
            return ['status' => $seen === [] ? 'missing' : 'mismatch', 'seen' => $shown, 'note' => $seen === [] ? null : 'The records there are not SRV records.'];
        }
        $ours = array_filter($targets, static fn (array $t): bool => $t[1] === strtolower($host) && $t[0] === $port);
        if ($ours !== []) {
            return ['status' => 'found', 'seen' => $shown, 'note' => count($ours) === count($targets) ? null : 'Other targets are published too: clients may connect there instead.'];
        }
        if (array_filter($targets, static fn (array $t): bool => $t[1] !== '.') === []) {
            return ['status' => 'mismatch', 'seen' => $shown, 'note' => 'The record says the service is not offered (target "."), so clients do not look further. Replace it with the value here.'];
        }
        if (array_filter($targets, static fn (array $t): bool => $t[1] === strtolower($host)) !== []) {
            return ['status' => 'mismatch', 'seen' => $shown, 'note' => "The record points at the mail server on another port: clients connect on port $port."];
        }
        return ['status' => 'mismatch', 'seen' => $shown, 'note' => 'The record points elsewhere: clients that read it are not set up for the mail server.'];
    }

    public static function defaultDmarc(string $domain): string
    {
        return 'v=DMARC1; p=none; rua=mailto:dmarc@' . $domain;
    }

    /**
     * The domain's MX records ("<priority> <host>") judged against the mail server's host.
     *
     * @param list<string> $seen
     * @return array{status: string, seen: ?string, note: ?string}
     */
    public static function judgeMx(string $host, array $seen): array
    {
        $shown = self::shown($seen);
        if ($seen === []) {
            return ['status' => 'missing', 'seen' => null, 'note' => null];
        }
        $hosts = array_map(static function (string $v): string {
            $parts = preg_split('/\s+/', trim($v)) ?: [];
            return strtolower(rtrim((string) end($parts), '.'));
        }, $seen);
        if (!in_array(strtolower($host), $hosts, true)) {
            return ['status' => 'mismatch', 'seen' => $shown, 'note' => 'The MX records point elsewhere: mail for this domain does not reach the mail server.'];
        }
        $others = count(array_filter($hosts, static fn (string $h): bool => $h !== strtolower($host)));
        return ['status' => 'found', 'seen' => $shown, 'note' => $others === 0 ? null : 'Other MX hosts are published too: senders may deliver there instead.'];
    }

    /**
     * The TXT records at the domain judged for SPF, with the value to publish: ours, or theirs with SES added.
     *
     * @param list<string> $seen
     * @return array{status: string, seen: ?string, note: ?string, value: string}
     */
    public static function judgeSpf(array $seen): array
    {
        $spf = array_values(array_filter($seen, self::isSpf(...)));
        if ($spf === []) {
            return ['status' => 'missing', 'seen' => null, 'note' => null, 'value' => self::DEFAULT_SPF];
        }
        $shown = self::shown($spf);
        if (count($spf) > 1) {
            return ['status' => 'mismatch', 'seen' => $shown, 'value' => self::mergeSpf($spf[0]),
                'note' => count($spf) . ' SPF records: receivers treat more than one as an error (RFC 7208 3.2). Merge them into one.'];
        }
        $record = trim(self::clean($spf[0]));
        if (self::hasSesInclude($record)) {
            return ['status' => 'found', 'seen' => $shown, 'note' => null, 'value' => $record];
        }
        $merged = self::mergeSpf($record);
        if (strlen($merged) > self::MAX_SHOWN) {
            return ['status' => 'mismatch', 'seen' => $shown, 'value' => self::DEFAULT_SPF,
                'note' => 'Your SPF record is too long to merge here: add ' . self::SES_INCLUDE . ' to it yourself.'];
        }
        $lookups = self::spfLookups($merged);
        $note = 'Your SPF record does not include SES, which sends this domain\'s mail: the value here is yours with ' . self::SES_INCLUDE . ' added.';
        if ($lookups > self::SPF_LOOKUPS) {
            $note = "With SES added, your SPF record needs $lookups DNS lookups at its top level, more than the " . self::SPF_LOOKUPS
                . ' SPF allows (RFC 7208 4.6.4): replace some includes by the addresses they stand for.';
        }
        return ['status' => 'mismatch', 'seen' => $shown, 'note' => $note, 'value' => $merged];
    }

    /**
     * The TXT records at _dmarc.<domain> judged: any one DMARC record with a policy counts.
     *
     * @param list<string> $seen
     * @return array{status: string, seen: ?string, note: ?string}
     */
    public static function judgeDmarc(array $seen): array
    {
        $dmarc = array_values(array_filter($seen, static fn (string $v): bool => preg_match('/^\s*v\s*=\s*DMARC1\s*(;|$)/i', $v) === 1));
        if ($dmarc === []) {
            return ['status' => $seen === [] ? 'missing' : 'mismatch', 'seen' => self::shown($seen), 'note' => $seen === [] ? null : 'The records there are not DMARC records.'];
        }
        $shown = self::shown($dmarc);
        if (count($dmarc) > 1) {
            return ['status' => 'mismatch', 'seen' => $shown, 'note' => count($dmarc) . ' DMARC records: receivers then apply none of them (RFC 7489 6.6.3). Keep one.'];
        }
        $policy = null;
        foreach (explode(';', $dmarc[0]) as $tag) {
            [$name, $value] = array_pad(explode('=', $tag, 2), 2, '');
            if (strtolower(trim($name)) === 'p') {
                $policy = strtolower(trim($value));
            }
        }
        return match ($policy) {
            'none' => ['status' => 'found', 'seen' => $shown, 'note' => 'Policy none: receivers only report. Move to quarantine once the reports show only your own mail.'],
            'quarantine', 'reject' => ['status' => 'found', 'seen' => $shown, 'note' => null],
            default => ['status' => 'mismatch', 'seen' => $shown, 'note' => 'The DMARC record has no valid policy (p=none, quarantine or reject), so receivers ignore it.'],
        };
    }

    /** The tenant's SPF record with include:amazonses.com added after v=spf1, nothing else changed. */
    public static function mergeSpf(string $record): string
    {
        $record = trim(self::clean($record));
        if (self::hasSesInclude($record)) {
            return $record;
        }
        $terms = preg_split('/\s+/', $record) ?: [];
        array_splice($terms, 1, 0, [self::SES_INCLUDE]);
        return implode(' ', $terms);
    }

    /** The terms of an SPF record that cost a DNS lookup, at its top level (includes count once each). */
    public static function spfLookups(string $record): int
    {
        $count = 0;
        foreach (preg_split('/\s+/', trim($record)) ?: [] as $term) {
            if (preg_match('/^[+\-~?]?(include:|exists:|a$|a[:\/]|mx$|mx[:\/]|ptr$|ptr:)|^redirect=/i', $term) === 1) {
                $count++;
            }
        }
        return $count;
    }

    private static function isSpf(string $value): bool
    {
        return preg_match('/^\s*v=spf1(\s|$)/i', $value) === 1;
    }

    private static function hasSesInclude(string $record): bool
    {
        return preg_match('/(^|\s)\+?include:amazonses\.com(\s|$)/i', $record) === 1;
    }

    /** Outside text made safe to keep and show: valid UTF-8, no control characters. */
    private static function clean(string $value): string
    {
        return (string) preg_replace('/[\x00-\x1F\x7F]+/', ' ', mb_scrub($value, 'UTF-8'));
    }

    /** @param list<string> $values */
    private static function shown(array $values): ?string
    {
        return $values === [] ? null : mb_substr(self::clean(implode(' | ', $values)), 0, self::MAX_SHOWN);
    }
}
