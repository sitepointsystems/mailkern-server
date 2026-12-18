<?php

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\MailServer\DomainConnect\DomainConnectHttp;
use Mailkern\Webhooks\SsrfException;

/**
 * DNS providers as tests see them: no request leaves the process. A URL answers what a test scripted for it
 * (answer), or fails as unreachable (down); any other URL is a test mistake and fails loudly. Every request is
 * recorded with the address it was pinned to.
 *
 * provider() scripts a provider that behaves like Cloudflare's documented one: settings with a synchronous flow for
 * the zone, and the template supported.
 */
final class FakeDomainConnectHttp implements DomainConnectHttp
{
    public const string API = 'api.dns-provider.example/v4/domainconnect';
    public const string SYNC = 'https://dash.dns-provider.example/domainconnect';
    public const string IP = '203.0.113.20';

    /** @var array<string, array{status: int, body: string}|false> */
    private array $answers = [];
    /** @var list<array{url: string, ip: string}> */
    public array $requests = [];

    /** A provider holding $zone, with its _domainconnect record and the address of its API host published in $dns. */
    public function provider(FakeDnsResolver $dns, string $zone, bool $template = true, array $settings = []): self
    {
        $dns->publish("_domainconnect.$zone", 'TXT', [self::API]);
        $dns->publish('api.dns-provider.example', 'A', [self::IP]);
        $this->answer('https://' . self::API . "/v2/$zone/settings", 200, json_encode($settings + [
            'providerId' => 'dns-provider.example',
            'providerName' => 'Example DNS',
            'providerDisplayName' => 'Example DNS',
            'urlSyncUX' => self::SYNC,
            'urlAPI' => 'https://' . self::API,
        ], JSON_THROW_ON_ERROR));
        $this->answer('https://' . self::API . '/v2/domainTemplates/providers/mailkern.com/services/mail', $template ? 200 : 404, '');
        return $this;
    }

    public function answer(string $url, int $status, string $body = ''): self
    {
        $this->answers[$url] = ['status' => $status, 'body' => $body];
        return $this;
    }

    public function down(string $url): self
    {
        $this->answers[$url] = false;
        return $this;
    }

    public function get(string $url, string $host, int $port, string $ip, float $timeout): array
    {
        $this->requests[] = ['url' => $url, 'ip' => $ip];
        if (!array_key_exists($url, $this->answers)) {
            throw new \LogicException("The test did not script an answer for $url.");
        }
        return $this->answers[$url] === false ? throw new SsrfException('Could not connect: Connection refused') : $this->answers[$url];
    }
}
