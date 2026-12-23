<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

use Mailkern\Domains\Dns\DnsLookupFailed;
use Mailkern\Domains\Dns\DnsResolver;

/**
 * Outbound HTTP for tenant-supplied URLs. The host is resolved once, every resolved address is checked against
 * private, loopback, link-local and metadata ranges, and the request is pinned to the checked address (the
 * client connects there, never resolving again) so a DNS rebind between check and connect cannot redirect it.
 * Redirects are refused, TLS is verified, bodies are read to a fixed cap.
 *
 * Copied from HeySender (Integrations/Webhooks/SsrfGuard, commit 8e7b90f). Changes: names are resolved
 * through Domains\Dns\DnsResolver (A and AAAA; only the DNS adapter may call PHP's resolver), so there is
 * no gethostbyname fallback; the request goes through WebhookHttp (curl) instead of Guzzle.
 */
final class SsrfGuard
{
    public const int MAX_BODY_BYTES = 65536;

    public function __construct(
        private readonly DnsResolver $dns,
        private readonly WebhookHttp $http,
        private readonly bool $allowLoopback = false,
        private readonly bool $allowHttp = false,
    ) {
    }

    /**
     * Validate a URL for use as a webhook target. Returns the normalised URL or throws with a tenant-facing
     * reason.
     *
     * @return array{url: string, host: string, port: int, ips: list<string>}
     */
    public function validateUrl(string $url): array
    {
        $url = trim($url);
        if (strlen($url) > 2000) {
            throw new SsrfException('The URL is too long (2000 characters at most).');
        }
        $parts = parse_url($url);
        if ($parts === false || !isset($parts['scheme'], $parts['host'])) {
            throw new SsrfException('Enter a full URL such as https://example.com/hooks/mailkern.');
        }
        $scheme = strtolower((string) $parts['scheme']);
        if ($scheme !== 'https' && !($scheme === 'http' && $this->allowHttp)) {
            throw new SsrfException('Webhook URLs must use https.');
        }
        if (isset($parts['user']) || isset($parts['pass'])) {
            throw new SsrfException('Do not put credentials in the URL. Use a secret path on your side instead, and check the signature.');
        }
        if (isset($parts['fragment'])) {
            throw new SsrfException('The URL cannot contain a fragment (#).');
        }
        $host = strtolower(rtrim((string) $parts['host'], '.'));
        $port = (int) ($parts['port'] ?? ($scheme === 'https' ? 443 : 80));
        if ($port < 1 || $port > 65535) {
            throw new SsrfException('Invalid port.');
        }
        $ips = $this->resolve($host);
        foreach ($ips as $ip) {
            if ($this->isForbidden($ip)) {
                throw new SsrfException("The host resolves to a private or reserved address ($ip), which webhooks cannot reach.");
            }
        }
        return ['url' => $url, 'host' => $host, 'port' => $port, 'ips' => $ips];
    }

    /**
     * POST a body with headers, pinned to a freshly checked address.
     *
     * @param array<string, string> $headers
     * @return array{status: int, body: string, latency_ms: int}
     */
    public function post(string $url, array $headers, string $body, float $connectTimeout = 10.0, float $timeout = 15.0): array
    {
        $checked = $this->validateUrl($url);
        $result = $this->http->post($checked['url'], $checked['host'], $checked['port'], $checked['ips'][0], $headers, $body, $connectTimeout, $timeout);
        $status = $result['status'];
        if ($status >= 300 && $status < 400) {
            throw new SsrfException("The endpoint answered with a redirect ($status). Webhooks do not follow redirects; point the URL at the final destination.", $status, $result['latency_ms']);
        }
        return $result;
    }

    /** @return list<string> */
    public function resolve(string $host): array
    {
        if (filter_var($host, FILTER_VALIDATE_IP) !== false) {
            return [$host];
        }
        if (str_starts_with($host, '[') && str_ends_with($host, ']')) {
            $inner = substr($host, 1, -1);
            if (filter_var($inner, FILTER_VALIDATE_IP, FILTER_FLAG_IPV6) !== false) {
                return [$inner];
            }
        }
        if (preg_match('/^(?=.{1,253}$)([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/i', $host) !== 1) {
            throw new SsrfException('That host name is not valid.');
        }
        $ips = [];
        foreach (['A', 'AAAA'] as $type) {
            try {
                foreach ($this->dns->lookup($host, $type) as $ip) {
                    if (filter_var($ip, FILTER_VALIDATE_IP) !== false) {
                        $ips[] = $ip;
                    }
                }
            } catch (DnsLookupFailed) {
                // Judged below: no address from either lookup means the host cannot be reached.
            }
        }
        if ($ips === []) {
            throw new SsrfException("The host $host does not resolve.");
        }
        return array_values(array_unique($ips));
    }

    public function isForbidden(string $ip): bool
    {
        $bin = @inet_pton($ip);
        if ($bin === false) {
            return true;
        }
        if (strlen($bin) === 16) {
            // IPv4-mapped IPv6 (::ffff:a.b.c.d) is judged as the IPv4 it wraps.
            if (substr($bin, 0, 12) === str_repeat("\0", 10) . "\xff\xff") {
                return $this->isForbidden(inet_ntop(substr($bin, 12)) ?: '0.0.0.0');
            }
            if ($bin === str_repeat("\0", 15) . "\x01") {
                return !$this->allowLoopback;
            }
            if ($bin === str_repeat("\0", 16)) {
                return true;
            }
            // NAT64 (64:ff9b::/96, 64:ff9b:1::/48) and 6to4 (2002::/16) can lead to a private IPv4 address (#1840)
            if (str_starts_with($bin, "\x00\x64\xff\x9b" . str_repeat("\0", 8)) || str_starts_with($bin, "\x00\x64\xff\x9b\x00\x01") || str_starts_with($bin, "\x20\x02")) {
                return true;
            }
            $first = ord($bin[0]);
            if (($first & 0xfe) === 0xfc) {
                return true; // fc00::/7 unique local
            }
            if ($first === 0xfe && (ord($bin[1]) & 0xc0) === 0x80) {
                return true; // fe80::/10 link local
            }
            return false;
        }
        $a = ord($bin[0]);
        $b = ord($bin[1]);
        if ($a === 127) {
            return !$this->allowLoopback;
        }
        if ($a === 0 || $a === 10) {
            return true;
        }
        if ($a === 172 && $b >= 16 && $b <= 31) {
            return true;
        }
        if ($a === 192 && $b === 168) {
            return true;
        }
        if ($a === 169 && $b === 254) {
            return true; // link local and cloud metadata
        }
        if ($a === 100 && $b >= 64 && $b <= 127) {
            return true; // carrier-grade NAT
        }
        if (($a === 198 && ($b === 18 || $b === 19)) || ($a === 192 && $b === 0 && ord($bin[2]) === 0)) {
            return true; // benchmarking and protocol assignments
        }
        if ($a >= 224) {
            return true; // multicast and reserved
        }
        return false;
    }
}
