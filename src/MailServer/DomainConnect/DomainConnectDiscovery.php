<?php

declare(strict_types=1);

namespace Mailkern\MailServer\DomainConnect;

use Mailkern\Domains\Dns\DnsLookupFailed;
use Mailkern\Domains\Dns\DnsResolver;
use Mailkern\Webhooks\SsrfException;
use Mailkern\Webhooks\SsrfGuard;

/**
 * Domain Connect discovery (work item #602; Domain Connect 2.3, "DNS Provider Discovery" and "Query Supported
 * Template"):
 *
 * 1. The TXT record `_domainconnect.<zone>` names the provider's API host (and maybe a path), like
 *    `api.cloudflare.com/client/v4/dns/domainconnect`. A mail domain may sit below its zone (mail.example.com in the
 *    zone example.com), so the names are tried from the domain up, to two labels and at most five names.
 * 2. `GET https://<that>/v2/<zone>/settings` gives the provider's id and name, `urlSyncUX` (no value: no synchronous
 *    flow) and `urlAPI`. A 404 means the provider does not hold that name as a zone: the next name up is tried.
 * 3. `GET <urlAPI>/v2/domainTemplates/providers/mailkern.com/services/mail`: 2xx, the template is supported; 404, not.
 *
 * Every URL comes from DNS the tenant controls, so each goes through the SsrfGuard (https, no private or reserved
 * address) and DomainConnectHttp (pinned, no redirects, a capped answer, a short timeout). What a provider answers is
 * outside text: names are cut and stripped before they are shown.
 */
final class DomainConnectDiscovery
{
    public const int MAX_NAMES = 5;
    public const float TIMEOUT = 5.0;

    public function __construct(
        private readonly DnsResolver $dns,
        private readonly SsrfGuard $guard,
        private readonly DomainConnectHttp $http,
    ) {
    }

    /** @throws DomainConnectUnavailable */
    public function discover(string $domain): DnsProvider
    {
        $labels = explode('.', strtolower(rtrim($domain, '.')));
        for ($i = 0; $i < self::MAX_NAMES && count($labels) - $i >= 2; $i++) {
            $zone = implode('.', array_slice($labels, $i));
            try {
                $txt = $this->dns->lookup('_domainconnect.' . $zone, 'TXT');
            } catch (DnsLookupFailed) {
                throw new DomainConnectUnavailable('provider_unreachable', "DNS did not answer for _domainconnect.$zone. Try again in a moment, or add the records by hand.");
            }
            $api = self::apiHost($txt);
            if ($api === null) {
                continue;
            }
            [$status, $settings] = $this->getJson("https://$api/v2/$zone/settings");
            if ($status === 404) {
                continue;
            }
            if ($status < 200 || $status > 299 || !is_array($settings)) {
                throw new DomainConnectUnavailable('provider_unreachable', "The DNS provider of $zone did not give its Domain Connect settings (HTTP $status). Add the records by hand, or try again later.");
            }
            return self::provider($zone, implode('.', array_slice($labels, 0, $i)), $settings);
        }
        throw new DomainConnectUnavailable('no_provider', "The DNS provider of $domain does not offer Domain Connect, so Mailkern cannot ask it to add the records. Add them by hand as listed below.");
    }

    /** @throws DomainConnectUnavailable when the provider does not support Mailkern's template or did not say */
    public function requireTemplate(DnsProvider $provider): void
    {
        $url = $provider->urlApi . '/v2/domainTemplates/providers/' . rawurlencode(DomainConnectTemplate::PROVIDER_ID) . '/services/' . rawurlencode(DomainConnectTemplate::SERVICE_ID);
        [$status] = $this->getJson($url, false);
        if ($status === 404) {
            throw new DomainConnectUnavailable('template_not_supported', "$provider->name offers Domain Connect, but has not enabled Mailkern's template yet. Add the records by hand as listed below.", $provider);
        }
        if ($status < 200 || $status > 299) {
            throw new DomainConnectUnavailable('provider_unreachable', "$provider->name did not say whether it supports Mailkern's template (HTTP $status). Add the records by hand, or try again later.", $provider);
        }
    }

    /**
     * The provider's API host from the _domainconnect TXT record: a host name with an optional path, nothing else.
     *
     * @param list<string> $txt
     */
    public static function apiHost(array $txt): ?string
    {
        foreach ($txt as $value) {
            $value = strtolower(trim(str_replace('"', '', $value)));
            $value = (string) preg_replace('#^https://#', '', rtrim($value, '/'));
            if (preg_match('#^(?=[^/]{1,253}(/|$))([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}(/[a-z0-9._~\-/]{0,200})?$#', $value) === 1) {
                return $value;
            }
        }
        return null;
    }

    /** @param array<mixed> $settings */
    private static function provider(string $zone, string $host, array $settings): DnsProvider
    {
        $id = is_string($settings['providerId'] ?? null) ? self::text($settings['providerId']) : '';
        $api = is_string($settings['urlAPI'] ?? null) ? self::httpsUrl($settings['urlAPI']) : null;
        if ($id === '' || $api === null) {
            throw new DomainConnectUnavailable('provider_unreachable', "The Domain Connect settings of $zone's DNS provider are incomplete. Add the records by hand.");
        }
        $display = $settings['providerDisplayName'] ?? $settings['providerName'] ?? null;
        $name = is_string($display) && self::text($display) !== '' ? self::text($display) : $id;
        $sync = is_string($settings['urlSyncUX'] ?? null) ? self::httpsUrl($settings['urlSyncUX']) : null;
        $provider = new DnsProvider($zone, $host, $id, $name, $sync, $api);
        if ($sync === null) {
            throw new DomainConnectUnavailable('sync_not_offered', "$name offers Domain Connect for $zone only to services it has set up one by one, not the page where you confirm the records. Add them by hand.", $provider);
        }
        return $provider;
    }

    /** @return array{0: int, 1: mixed} the status, and the decoded JSON when asked for */
    private function getJson(string $url, bool $decode = true): array
    {
        try {
            $checked = $this->guard->validateUrl($url);
            $answer = $this->http->get($checked['url'], $checked['host'], $checked['port'], $checked['ips'][0], self::TIMEOUT);
        } catch (SsrfException $e) {
            $host = (string) parse_url($url, PHP_URL_HOST);
            throw new DomainConnectUnavailable('provider_unreachable', "Mailkern could not reach the DNS provider's Domain Connect service at $host: " . $e->getMessage() . ' Add the records by hand.');
        }
        if (!$decode || $answer['status'] < 200 || $answer['status'] > 299) {
            return [$answer['status'], null];
        }
        try {
            return [$answer['status'], json_decode($answer['body'], true, 16, JSON_THROW_ON_ERROR)];
        } catch (\JsonException) {
            return [$answer['status'], null];
        }
    }

    private static function httpsUrl(string $url): ?string
    {
        $url = rtrim(trim($url), '/');
        $parts = parse_url($url);
        if ($parts === false || strtolower($parts['scheme'] ?? '') !== 'https' || !isset($parts['host']) || isset($parts['user']) || isset($parts['query']) || isset($parts['fragment']) || strlen($url) > 500) {
            return null;
        }
        return $url;
    }

    private static function text(string $value): string
    {
        return mb_substr(trim((string) preg_replace('/[\x00-\x1F\x7F]+/', ' ', mb_scrub($value, 'UTF-8'))), 0, 100);
    }
}
