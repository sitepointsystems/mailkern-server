<?php

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\Webhooks\SsrfException;
use Mailkern\Webhooks\WebhookHttp;

/**
 * Webhook endpoints as the browser proof sees them: no request leaves the process. The answer depends on the
 * URL's path, like the integration tests' receiver: a path ending in /ok answers 200, /fail 500, /redirect 302,
 * /down cannot be reached; anything else 404. Every request is recorded (in memory, and in the file given, so
 * the proof's next request can show what arrived).
 */
final class FakeWebhookHttp implements WebhookHttp
{
    /** @var list<array{url: string, ip: string, headers: array<string, string>, body: string}> */
    public array $requests = [];

    public function __construct(private readonly ?string $logFile = null)
    {
    }

    public function post(string $url, string $host, int $port, string $ip, array $headers, string $body, float $connectTimeout, float $timeout): array
    {
        $request = ['url' => $url, 'ip' => $ip, 'headers' => $headers, 'body' => $body];
        $this->requests[] = $request;
        if ($this->logFile !== null) {
            file_put_contents($this->logFile, json_encode($request) . "\n", FILE_APPEND | LOCK_EX);
        }
        $path = (string) parse_url($url, PHP_URL_PATH);
        return match (true) {
            str_ends_with($path, '/ok') => ['status' => 200, 'body' => '{"received":true}', 'latency_ms' => 42],
            str_ends_with($path, '/fail') => ['status' => 500, 'body' => '{"error":"receiver exploded"}', 'latency_ms' => 87],
            str_ends_with($path, '/redirect') => ['status' => 302, 'body' => '', 'latency_ms' => 12],
            str_ends_with($path, '/down') => throw new SsrfException('Could not connect: Connection refused', null, 3),
            default => ['status' => 404, 'body' => '{"error":"not found"}', 'latency_ms' => 15],
        };
    }
}
