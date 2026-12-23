<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Domains\Dns\DnsLookupFailed;
use Mailkern\Domains\Dns\DnsResolver;
use Mailkern\Kernel\Failure;
use Mailkern\MailServer\ClientSetup\ClientServers;
use Mailkern\MailServer\DomainConnect\DomainConnectHttp;
use Mailkern\MailServer\MailDirectory;
use Mailkern\Shared\Email;
use Mailkern\Webhooks\SsrfException;
use Mailkern\Webhooks\SsrfGuard;

/**
 * The servers of a Mailkern address, from the address alone (work item #1840):
 *
 * 1. A domain this installation serves (the ones its own autoconfig answers for): this installation's own servers
 *    (ClientServers), with no request on the network.
 * 2. The domain's autoconfig over HTTPS: autoconfig.<domain>, then /.well-known/autoconfig on the domain itself.
 * 3. Its SRV records (RFC 6186, RFC 8314): _imaps._tcp, and _submissions._tcp or else _submission._tcp.
 *
 * Only the domain is asked about, never the address, so nothing here says whether a mailbox exists. The domain is the
 * person's to type, so each request goes through the SsrfGuard and is pinned to the address it checked, over https
 * with the certificate verified and no redirect followed. Only servers over TLS are taken (IMAP on implicit TLS, SMTP
 * on implicit TLS or STARTTLS), and one on a private address is refused. The mail server checks the address again
 * when it connects, and the certificate against the server's name.
 */
final class LinkedServersLookup
{
    public const float TIMEOUT = 5.0;

    public function __construct(
        private readonly MailDirectory $directory,
        private readonly ?ClientServers $here,
        private readonly DnsResolver $dns,
        private readonly SsrfGuard $guard,
        private readonly DomainConnectHttp $http,
    ) {
    }

    /** This installation's own servers when it serves the address's domain, else null. Asks nothing on the network. */
    public function here(string $address): ?LinkedServers
    {
        return $this->here === null || $this->directory->domain(Email::domain($address)) === null ? null : LinkedServers::ofHere($this->here);
    }

    /**
     * Whether the mail server may try this login (#1850). At this installation's own host, for either server and whoever
     * named it, not a wrong one: the mail server connects there from its own address, and a few wrong logins from one
     * address close it for all that come from there, the linked accounts of others among them. A mailbox that does not
     * exist is not told from a wrong password. A right password that may not log in now (a paused mailbox, a protocol it
     * may not use) closes nothing, so the mail server answers that one as it always did. The caller counts the try first.
     *
     * @param array{host: string, port: int} $imap
     * @param array{host: string, port: int, security: string} $smtp
     */
    public function mayTry(array $imap, array $smtp, string $username, #[\SensitiveParameter] string $password): bool
    {
        if ($this->here === null || !in_array($this->here->host, [$imap['host'], $smtp['host']], true)) {
            return true;
        }
        try {
            $this->directory->authenticate($username, $password, 'imap');
            return true;
        } catch (Failure $f) {
            return $f->status !== 401;
        }
    }

    /** What the address's domain says its servers are, or null when it says nothing usable. */
    public function elsewhere(string $address): ?LinkedServers
    {
        $domain = Email::domain($address);
        if (!self::host($domain)) {
            return null;
        }
        $found = $this->autoconfig($domain) ?? $this->srv($domain);
        if ($found === null) {
            return null;
        }
        foreach (['IMAP' => $found->imap['host'], 'SMTP' => $found->smtp['host']] as $label => $host) {
            try {
                $ips = $this->guard->resolve($host);
            } catch (SsrfException) {
                continue; // it does not resolve now: the test says that it cannot be reached
            }
            foreach ($ips as $ip) {
                if ($this->guard->isForbidden($ip)) {
                    throw Failure::field('/address', 'address_refused', LinkedAccountCheckResult::part('address_refused', $label)['message']);
                }
            }
        }
        return $found;
    }

    private function autoconfig(string $domain): ?LinkedServers
    {
        foreach (["https://autoconfig.$domain/mail/config-v1.1.xml", "https://$domain/.well-known/autoconfig/mail/config-v1.1.xml"] as $url) {
            try {
                $checked = $this->guard->validateUrl($url);
                $answer = $this->http->get($checked['url'], $checked['host'], $checked['port'], $checked['ips'][0], self::TIMEOUT);
            } catch (SsrfException) {
                continue; // no such host, a private address, or no answer
            }
            $found = $answer['status'] === 200 ? self::parse($answer['body']) : null;
            if ($found !== null) {
                return $found;
            }
        }
        return null;
    }

    /** The first usable IMAP and SMTP server of a clientConfig (autoconfig 1.1); null when either is missing. */
    public static function parse(string $body): ?LinkedServers
    {
        if (stripos($body, '<!DOCTYPE') !== false) {
            return null; // an autoconfig answer has none, so no entity is ever expanded
        }
        $xml = @simplexml_load_string($body, \SimpleXMLElement::class, LIBXML_NONET);
        if ($xml === false || $xml->getName() !== 'clientConfig' || !isset($xml->emailProvider)) {
            return null;
        }
        $imap = self::first($xml->emailProvider->incomingServer, 'imap', ['SSL' => 'tls']);
        $smtp = self::first($xml->emailProvider->outgoingServer, 'smtp', ['SSL' => 'tls', 'STARTTLS' => 'starttls']);
        if ($imap === null || $smtp === null) {
            return null;
        }
        return new LinkedServers(LinkedServers::AUTOCONFIG, ['host' => $imap['host'], 'port' => $imap['port']], $smtp);
    }

    /**
     * @param iterable<\SimpleXMLElement> $servers
     * @param array<string, string> $sockets the socketTypes taken, and the security each is
     * @return array{host: string, port: int, security: string}|null
     */
    private static function first(iterable $servers, string $type, array $sockets): ?array
    {
        foreach ($servers as $server) {
            $host = strtolower(trim((string) $server->hostname));
            $port = trim((string) $server->port);
            $security = $sockets[strtoupper(trim((string) $server->socketType))] ?? null;
            // Mailkern's login is the address; a server that wants another one is not a Mailkern server
            $login = trim((string) $server->username);
            if ((string) $server['type'] === $type && $security !== null && self::host($host) && self::port($port) && ($login === '' || $login === '%EMAILADDRESS%')) {
                return ['host' => $host, 'port' => (int) $port, 'security' => $security];
            }
        }
        return null;
    }

    private function srv(string $domain): ?LinkedServers
    {
        $imap = $this->service("_imaps._tcp.$domain");
        if ($imap === null) {
            return null;
        }
        $security = 'tls';
        $smtp = $this->service("_submissions._tcp.$domain");
        if ($smtp === null) {
            $security = 'starttls';
            $smtp = $this->service("_submission._tcp.$domain");
        }
        return $smtp === null ? null : new LinkedServers(LinkedServers::SRV, $imap, $smtp + ['security' => $security]);
    }

    /** The service's server of the lowest priority, then the highest weight. @return array{host: string, port: int}|null */
    private function service(string $name): ?array
    {
        try {
            $records = $this->dns->lookup($name, 'SRV');
        } catch (DnsLookupFailed) {
            return null;
        }
        $found = [];
        foreach ($records as $record) {
            // "." as the target says that the service is not offered: it is no host name
            if (preg_match('/^(\d+) (\d+) (\d+) (\S+)$/', $record, $m) === 1 && self::host($m[4]) && self::port($m[3])) {
                $found[] = [(int) $m[1], -(int) $m[2], $m[4], (int) $m[3]];
            }
        }
        sort($found);
        return $found === [] ? null : ['host' => $found[0][2], 'port' => $found[0][3]];
    }

    /** A domain name, not an address: the certificate is checked against it. */
    private static function host(string $host): bool
    {
        return MailDirectory::validDomain($host) && preg_match('/[a-z]/', $host) === 1;
    }

    private static function port(string $port): bool
    {
        return preg_match('/^[1-9]\d{0,4}$/', $port) === 1 && (int) $port <= 65535;
    }
}
