<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

/**
 * The one HTTP call webhooks make: POST a signed body to an endpoint, connected to the address the SsrfGuard
 * checked (never resolved again), without following redirects, reading at most SsrfGuard::MAX_BODY_BYTES of
 * the answer. The guard checks the URL first; this only moves bytes.
 *
 * The real one is CurlWebhookHttp (PHP's curl extension; no new dependency, the owner's answer to question 269).
 * The test environment gets LocalOnlyWebhookHttp, which refuses every address that is not this machine's;
 * the browser proof uses a fake (tests/Fakes/FakeWebhookHttp.php).
 */
interface WebhookHttp
{
    /**
     * @param array<string, string> $headers
     * @return array{status: int, body: string, latency_ms: int}
     * @throws SsrfException when no answer came (connection, TLS, timeout), with the reason to show
     */
    public function post(string $url, string $host, int $port, string $ip, array $headers, string $body, float $connectTimeout, float $timeout): array;
}
