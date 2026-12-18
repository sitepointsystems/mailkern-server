<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/**
 * The public Mailkern API, called with the API key as a Bearer token, exactly as a customer calls it. The key is
 * only revealed here, into the Authorization header.
 */
final class ApiClient
{
    public function __construct(
        private readonly Http $http,
        private readonly string $baseUrl,
        private readonly ApiKeySecret $key,
    ) {
    }

    /**
     * Checks a base URL: https (http only for this machine), no user, query or fragment. Returns it without a
     * trailing slash.
     */
    public static function baseUrl(string $url): string
    {
        $parts = parse_url($url);
        $scheme = strtolower((string) ($parts['scheme'] ?? ''));
        $host = strtolower((string) ($parts['host'] ?? ''));
        if ($parts === false || $host === '' || isset($parts['user']) || isset($parts['pass']) || isset($parts['query']) || isset($parts['fragment'])) {
            throw new LiveCheckError('--base-url must be a plain URL such as https://app.mailkern.com, without a user, query or fragment.');
        }
        $local = in_array($host, ['localhost', '127.0.0.1', '[::1]'], true);
        if ($scheme !== 'https' && !($scheme === 'http' && $local)) {
            throw new LiveCheckError('--base-url must use https (http only for localhost): the API key travels in the request.');
        }

        return rtrim($url, '/');
    }

    /** @param array<string, string|int> $query */
    public function get(string $path, array $query = []): ApiReply
    {
        return $this->call('GET', $path . ($query === [] ? '' : '?' . http_build_query($query)), null, []);
    }

    /** @param array<string, mixed> $payload */
    public function post(string $path, array $payload, ?string $idempotencyKey = null): ApiReply
    {
        $headers = ['Content-Type: application/json'];
        if ($idempotencyKey !== null) {
            $headers[] = 'Idempotency-Key: ' . $idempotencyKey;
        }

        return $this->call('POST', $path, json_encode($payload, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE), $headers);
    }

    /** @param list<string> $extra */
    private function call(string $method, string $path, ?string $body, array $extra): ApiReply
    {
        $headers = array_merge([
            'Authorization: Bearer ' . $this->key->reveal(),
            'Accept: application/json',
            'User-Agent: mailkern-ses-live-check',
        ], $extra);
        $reply = $this->http->request($method, $this->baseUrl . $path, $headers, $body);
        $json = null;
        if ($reply->body !== '') {
            $decoded = json_decode($reply->body, true);
            $json = is_array($decoded) ? $decoded : null;
        }

        return new ApiReply($method, $path, $reply->status, $reply->body, $json);
    }
}
