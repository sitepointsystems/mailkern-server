<?php

declare(strict_types=1);

namespace Mailkern\Feedback;

use Mailkern\Kernel\RedisProvider;

/**
 * SnsHttp over PHP's own HTTPS stream (no new dependency): the peer's certificate and host name are
 * verified, redirects are not followed, 3 seconds to connect and 5 in all, at most 64 KiB read. Signing
 * certificates are cached in Redis for a day by URL (HeySender's HttpCertFetcher), so a burst of feedback
 * fetches each certificate once; without Redis every message fetches it.
 */
final class StreamSnsHttp implements SnsHttp
{
    private const int MAX_BYTES = 65536;

    public function __construct(private readonly ?RedisProvider $redis = null)
    {
    }

    public function certificate(string $url): string
    {
        if (!SnsVerifier::isAwsUrl($url)) {
            throw new \RuntimeException('Refusing to fetch a certificate from a host that is not Amazon SNS.');
        }
        $key = 'mk:sns:cert:' . hash('sha256', $url);
        $cached = $this->cached($key);
        if ($cached !== null) {
            return $cached;
        }
        [$status, $body] = $this->get($url);
        if ($status !== 200 || !str_contains($body, 'BEGIN CERTIFICATE')) {
            throw new \RuntimeException("The SNS certificate URL answered $status without a certificate.");
        }
        try {
            $this->redis?->get()->setex($key, 86400, $body);
        } catch (\Throwable) {
        }
        return $body;
    }

    public function confirmSubscription(string $url): void
    {
        if (!SnsVerifier::isAwsUrl($url)) {
            throw new \RuntimeException('Refusing to confirm a subscription at a host that is not Amazon SNS.');
        }
        [$status] = $this->get($url);
        if ($status !== 200) {
            throw new \RuntimeException("SNS answered $status to the subscription confirmation.");
        }
    }

    private function cached(string $key): ?string
    {
        try {
            $value = $this->redis?->get()->get($key);
        } catch (\Throwable) {
            return null;
        }
        return is_string($value) && str_contains($value, 'BEGIN CERTIFICATE') ? $value : null;
    }

    /** @return array{0: int, 1: string} the status and at most MAX_BYTES of the body */
    private function get(string $url): array
    {
        $context = stream_context_create([
            'http' => ['method' => 'GET', 'timeout' => 5, 'follow_location' => 0, 'max_redirects' => 0, 'ignore_errors' => true, 'header' => "User-Agent: Mailkern\r\n"],
            'ssl' => ['verify_peer' => true, 'verify_peer_name' => true, 'allow_self_signed' => false],
        ]);
        $previous = ini_set('default_socket_timeout', '3');
        try {
            $handle = @fopen($url, 'rb', false, $context);
            if ($handle === false) {
                throw new \RuntimeException('Amazon SNS could not be reached.');
            }
            $body = (string) stream_get_contents($handle, self::MAX_BYTES);
            $meta = stream_get_meta_data($handle);
            fclose($handle);
        } finally {
            if ($previous !== false) {
                ini_set('default_socket_timeout', $previous);
            }
        }
        $status = 0;
        foreach ((array) ($meta['wrapper_data'] ?? []) as $line) {
            if (preg_match('#^HTTP/\S+\s+(\d{3})#', (string) $line, $m) === 1) {
                $status = (int) $m[1];
            }
        }
        return [$status, $body];
    }
}
