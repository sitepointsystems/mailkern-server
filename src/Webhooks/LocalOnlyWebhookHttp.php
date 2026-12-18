<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

/**
 * The webhook HTTP client of the test environment (APP_ENV=test): it posts only to this machine (127.0.0.0/8
 * and ::1), where a test runs its own receiver, and refuses every other address before any connection is
 * made. So no test can reach a live service, even with a resolvable name or a public address in hand
 * (Architecture\NoLiveCallsTest::testTheTestEnvironmentRefusesNonLocalHosts).
 */
final class LocalOnlyWebhookHttp implements WebhookHttp
{
    public const string MESSAGE = 'Live webhook calls are switched off in the test environment: only this machine can be reached.';

    public function __construct(private readonly WebhookHttp $local = new CurlWebhookHttp())
    {
    }

    public function post(string $url, string $host, int $port, string $ip, array $headers, string $body, float $connectTimeout, float $timeout): array
    {
        if (!self::isLocal($ip) || !in_array(strtolower($host), [$ip, 'localhost', '[' . $ip . ']'], true)) {
            throw new SsrfException(self::MESSAGE);
        }
        return $this->local->post($url, $host, $port, $ip, $headers, $body, $connectTimeout, $timeout);
    }

    public static function isLocal(string $ip): bool
    {
        $bin = @inet_pton($ip);
        if ($bin === false) {
            return false;
        }
        return strlen($bin) === 4 ? ord($bin[0]) === 127 : $bin === str_repeat("\0", 15) . "\x01";
    }
}
