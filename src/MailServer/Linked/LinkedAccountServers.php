<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Domains\Dns\DnsLookupFailed;
use Mailkern\Domains\Dns\DnsResolver;
use Mailkern\Kernel\Failure;
use Mailkern\MailServer\ClientSetup\ClientServers;
use Mailkern\MailServer\MailDirectory;
use Mailkern\Shared\Email;
use Mailkern\Webhooks\SsrfException;
use Mailkern\Webhooks\SsrfGuard;

/**
 * The servers of a linked account with the preset `mailkern` (work item #1840), found from its address:
 *
 * 1. An address on a mail domain this installation serves: its own servers (ClientServers, the value every set-up
 *    answer is built from). Nothing is asked over the network, and nothing is kept: current() reads them again at each
 *    use of the account, so a change of the host or a port is followed by the accounts already linked.
 * 2. Any other address: the domain's autoconfig over HTTPS (autoconfig.<domain>, then /.well-known on the domain), then
 *    its SRV records (RFC 6186, RFC 8314). Those servers are kept with the account, and named in the test's answer.
 * 3. Nothing found: 422 servers_not_found under /address.
 *
 * What step 2 takes, as the address was typed by a person and its domain may be anyone's:
 *
 * - TLS from the first byte for IMAP; that or STARTTLS for SMTP. An entry without TLS is passed over. The mail server
 *   checks the certificate against the server's name when it connects.
 * - No private or reserved address: each host's addresses are checked (SsrfGuard) for the autoconfig request, for each
 *   redirect of it (https on port 443, at most MAX_REDIRECTS) and for the servers found, and a request goes to the
 *   address that was checked. The mail server checks again the address it connects to. A domain that points only there
 *   is 422 address_refused under /address.
 * - The address itself is not sent: only its domain is asked about.
 * - SECONDS in all, as the call then has to test the login too.
 */
final class LinkedAccountServers
{
    /** Where servers that were looked up came from. */
    public const string AUTOCONFIG = 'autoconfig';
    public const string SRV = 'srv';

    public const string NOT_FOUND = 'servers_not_found';

    private const float SECONDS = 8.0;
    private const float REQUEST_SECONDS = 4.0;
    private const int MAX_REDIRECTS = 3;

    public function __construct(
        private readonly MailDirectory $directory,
        /** Where mail clients connect to this installation; null when it names no host for them. */
        private readonly ?ClientServers $own,
        private readonly DnsResolver $dns,
        private readonly AutoconfigHttp $http,
        /** @var \Closure(DnsResolver): SsrfGuard the address check over that DNS, strict in every environment: no http, no loopback */
        private readonly \Closure $guard,
    ) {
    }

    /**
     * This installation's own servers, when the address is on a mail domain it serves; null otherwise.
     *
     * @return array{imap: array{host: string, port: int}, smtp: array{host: string, port: int, security: string}}|null
     */
    public function own(string $address): ?array
    {
        $domain = Email::domain(Email::canonical($address) ?? '');
        if ($this->own === null || $domain === '' || $this->directory->domain($domain) === null) {
            return null;
        }
        return [
            'imap' => ['host' => $this->own->host, 'port' => $this->own->imapsPort],
            'smtp' => ['host' => $this->own->host, 'port' => $this->own->submissionsPort, 'security' => 'tls'],
        ];
    }

    /**
     * Rows of linked_accounts with the servers to use now: an account of preset `mailkern` on a domain served here gets
     * this installation's own, and `own_servers` true; every other row is as it is stored.
     *
     * @param list<array<string, mixed>> $rows
     * @return list<array<string, mixed>>
     */
    public function current(array $rows): array
    {
        $known = [];
        foreach ($rows as &$row) {
            if ($row['preset'] !== LinkedAccountPresets::MAILKERN) {
                continue;
            }
            $address = (string) $row['address'];
            $domain = Email::domain($address);
            if (!array_key_exists($domain, $known)) {
                $known[$domain] = $this->own($address);
            }
            if ($known[$domain] !== null) {
                ['imap' => $imap, 'smtp' => $smtp] = $known[$domain];
                $row = ['imap_host' => $imap['host'], 'imap_port' => $imap['port'], 'smtp_host' => $smtp['host'], 'smtp_port' => $smtp['port'],
                    'smtp_security' => $smtp['security'], 'own_servers' => true] + $row;
            }
        }
        return $rows;
    }

    /**
     * Whether these are this installation's own servers, on the ports it names itself: an outcome there tells nothing
     * that its set-up answers do not.
     *
     * @param array{host: string, port: int} $imap
     * @param array{host: string, port: int, security: string} $smtp
     */
    public function areOwn(array $imap, array $smtp): bool
    {
        return $this->own !== null && $imap['host'] === $this->own->host && $imap['port'] === $this->own->imapsPort
            && $smtp['host'] === $this->own->host && $smtp['port'] === $this->own->submissionsPort;
    }

    /**
     * Whether a login may be tried at these servers: at this installation's own host only one that is right, for both.
     * The mail server connects there from its own address, and a few wrong logins from one address close it to every
     * login from there (docs/MAILSERVER.md section 4), which would pause other people's linked accounts too. So a wrong
     * one is answered here, the same for a mailbox that does not exist.
     *
     * @param array{host: string, port: int} $imap
     * @param array{host: string, port: int, security: string} $smtp
     */
    public function mayTry(array $imap, array $smtp, string $username, #[\SensitiveParameter] string $password): bool
    {
        if ($this->own === null || ($imap['host'] !== $this->own->host && $smtp['host'] !== $this->own->host)) {
            return true;
        }
        try {
            $mailbox = $this->directory->authenticate($username, $password, 'imap');
        } catch (Failure) {
            return false;
        }
        return in_array('smtp', $mailbox->protocols, true);
    }

    /**
     * Step 2 for an address that is not on a domain served here: the servers its domain names, or a 422 under /address.
     *
     * @return array{source: string, imap: array{host: string, port: int}, smtp: array{host: string, port: int, security: string}}
     */
    public function lookUp(string $address): array
    {
        $domain = Email::domain(Email::canonical($address) ?? '');
        $end = hrtime(true) + (int) (self::SECONDS * 1e9);
        $left = static fn (): float => ($end - hrtime(true)) / 1e9;
        $dns = new LookupDns($this->dns, $left);
        $guard = ($this->guard)($dns);
        $private = false;
        foreach ($domain === '' ? [] : [self::AUTOCONFIG, self::SRV] as $source) {
            $found = $source === self::AUTOCONFIG ? $this->autoconfig($guard, $domain, $left, $private) : self::srv($dns, $domain);
            if ($found !== null && self::isPublic($guard, $found['imap']['host'], $private) && self::isPublic($guard, $found['smtp']['host'], $private)) {
                return ['source' => $source] + $found;
            }
        }
        if ($private) {
            throw Failure::field('/address', 'address_refused', "The mail servers of $domain are not on the internet (a private or local address). A linked account does not connect there.");
        }
        throw Failure::field('/address', self::NOT_FOUND, 'No mail servers were found for ' . ($domain === '' ? 'this address' : $domain) . '. Check the address, or choose another provider and type the servers.');
    }

    /**
     * The servers of the domain's autoconfig file: the first place that answers with one that can be used.
     *
     * @param \Closure(): float $left
     * @return array{imap: array{host: string, port: int}, smtp: array{host: string, port: int, security: string}}|null
     */
    private function autoconfig(SsrfGuard $guard, string $domain, \Closure $left, bool &$private): ?array
    {
        foreach (["https://autoconfig.$domain/mail/config-v1.1.xml", "https://$domain/.well-known/autoconfig/mail/config-v1.1.xml"] as $url) {
            $body = $this->get($guard, $url, $left, $private);
            $found = $body === null ? null : self::read($body, $domain);
            if ($found !== null) {
                return $found;
            }
        }
        return null;
    }

    /**
     * The body at $url, each redirect checked as a URL of its own; null when there is none to be had.
     *
     * @param \Closure(): float $left
     */
    private function get(SsrfGuard $guard, string $url, \Closure $left, bool &$private): ?string
    {
        for ($hop = 0; $hop <= self::MAX_REDIRECTS; $hop++) {
            $parts = parse_url($url);
            $host = strtolower((string) ($parts['host'] ?? ''));
            if (!is_array($parts) || ($parts['scheme'] ?? '') !== 'https' || ($parts['port'] ?? 443) !== 443 || !self::isPublic($guard, $host, $private)) {
                return null;
            }
            try {
                // the addresses are asked for once (LookupDns), so these are the ones just checked
                $checked = $guard->validateUrl($url);
                $time = min(self::REQUEST_SECONDS, $left());
                if ($time <= 0) {
                    return null;
                }
                $answer = $this->http->get($checked['url'], $checked['host'], $checked['port'], $checked['ips'][0], $time);
            } catch (SsrfException) {
                return null;
            }
            if ($answer['status'] === 200) {
                return $answer['body'];
            }
            if (!in_array($answer['status'], [301, 302, 303, 307, 308], true) || $answer['location'] === null) {
                return null;
            }
            $url = str_starts_with($answer['location'], '/') && !str_starts_with($answer['location'], '//') ? "https://$host" . $answer['location'] : $answer['location'];
        }
        return null;
    }

    /**
     * The first IMAP and the first SMTP server of a clientConfig (1.1) that are reached over TLS.
     *
     * @return array{imap: array{host: string, port: int}, smtp: array{host: string, port: int, security: string}}|null
     */
    private static function read(string $body, string $domain): ?array
    {
        if (stripos($body, '<!DOCTYPE') !== false) {
            return null; // no clientConfig has one, and it could declare entities
        }
        $xml = @simplexml_load_string($body, \SimpleXMLElement::class, LIBXML_NONET);
        if ($xml === false || $xml->getName() !== 'clientConfig') {
            return null;
        }
        $first = static function (string $element, string $type, array $sockets) use ($xml, $domain): ?array {
            foreach ($xml->emailProvider->{$element} ?? [] as $server) {
                $security = $sockets[strtoupper(trim((string) $server->socketType))] ?? null;
                $host = self::host(str_ireplace('%EMAILDOMAIN%', $domain, trim((string) $server->hostname)));
                $port = self::port(trim((string) $server->port));
                if ((string) $server['type'] === $type && $security !== null && $host !== null && $port !== null) {
                    return ['host' => $host, 'port' => $port, 'security' => $security];
                }
            }
            return null;
        };
        $imap = $first('incomingServer', 'imap', ['SSL' => 'tls']);
        $smtp = $first('outgoingServer', 'smtp', ['SSL' => 'tls', 'STARTTLS' => 'starttls']);
        return $imap === null || $smtp === null ? null : ['imap' => ['host' => $imap['host'], 'port' => $imap['port']], 'smtp' => $smtp];
    }

    /**
     * The servers of the domain's SRV records: IMAP and submission over TLS from the first byte, or submission with
     * STARTTLS when that is all there is.
     *
     * @return array{imap: array{host: string, port: int}, smtp: array{host: string, port: int, security: string}}|null
     */
    private static function srv(DnsResolver $dns, string $domain): ?array
    {
        $imap = self::target($dns, "_imaps._tcp.$domain");
        if ($imap === null) {
            return null;
        }
        $security = 'tls';
        $smtp = self::target($dns, "_submissions._tcp.$domain");
        if ($smtp === null) {
            $security = 'starttls';
            $smtp = self::target($dns, "_submission._tcp.$domain");
        }
        return $smtp === null ? null : ['imap' => $imap, 'smtp' => $smtp + ['security' => $security]];
    }

    /** @return array{host: string, port: int}|null the record with the lowest priority, then the highest weight */
    private static function target(DnsResolver $dns, string $name): ?array
    {
        try {
            $records = array_map(static fn (string $r): array => explode(' ', $r), $dns->lookup($name, 'SRV'));
        } catch (DnsLookupFailed) {
            return null;
        }
        usort($records, static fn (array $a, array $b): int => [(int) $a[0], -(int) ($a[1] ?? 0)] <=> [(int) $b[0], -(int) ($b[1] ?? 0)]);
        foreach ($records as $record) {
            $host = self::host($record[3] ?? ''); // "." says the service is not offered
            $port = self::port($record[2] ?? '');
            if ($host !== null && $port !== null) {
                return ['host' => $host, 'port' => $port];
            }
        }
        return null;
    }

    /** Whether $host has addresses and all of them are public; $private is set when one is not. */
    private static function isPublic(SsrfGuard $guard, string $host, bool &$private): bool
    {
        if (self::host($host) === null) {
            return false;
        }
        try {
            $addresses = $guard->resolve($host);
        } catch (SsrfException) {
            return false;
        }
        if (array_any($addresses, static fn (string $ip): bool => $guard->isForbidden($ip))) {
            $private = true;
            return false;
        }
        return true;
    }

    /** A server's name, lower case; null for anything else, an address too (the certificate is checked against a name). */
    private static function host(string $host): ?string
    {
        $host = strtolower(rtrim($host, '.'));
        $name = strlen($host) <= 253 && preg_match('/^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$/D', $host) === 1;
        return $name ? $host : null;
    }

    private static function port(string $port): ?int
    {
        return preg_match('/^[0-9]{1,5}$/D', $port) === 1 && (int) $port >= 1 && (int) $port <= 65535 ? (int) $port : null;
    }
}
