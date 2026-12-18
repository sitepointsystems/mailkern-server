<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

/**
 * WebhookHttp on PHP's curl extension. HeySender's SsrfGuard posted through Guzzle with the same curl
 * options; Mailkern calls curl directly (the owner chose the extension over guzzlehttp/guzzle, question 269):
 *
 * - CURLOPT_RESOLVE pins the connection to the checked address; the URL keeps its host for TLS and Host, so
 *   a DNS rebind between the check and the connection cannot redirect it;
 * - redirects are not followed, only http and https are allowed, the peer's certificate is verified;
 * - the answer is read to a fixed cap; a bigger one is cut there, not refused.
 */
final class CurlWebhookHttp implements WebhookHttp
{
    public function post(string $url, string $host, int $port, string $ip, array $headers, string $body, float $connectTimeout, float $timeout): array
    {
        $handle = curl_init();
        $read = '';
        $lines = [];
        foreach ($headers as $name => $value) {
            $lines[] = $name . ': ' . $value;
        }
        $lines[] = 'Expect:';
        curl_setopt_array($handle, [
            CURLOPT_URL => $url,
            CURLOPT_POST => true,
            CURLOPT_POSTFIELDS => $body,
            CURLOPT_HTTPHEADER => $lines,
            CURLOPT_RESOLVE => [sprintf('%s:%d:%s', $host, $port, str_contains($ip, ':') ? '[' . $ip . ']' : $ip)],
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROTOCOLS => CURLPROTO_HTTP | CURLPROTO_HTTPS,
            CURLOPT_SSL_VERIFYPEER => true,
            CURLOPT_SSL_VERIFYHOST => 2,
            CURLOPT_CONNECTTIMEOUT_MS => (int) ($connectTimeout * 1000),
            CURLOPT_TIMEOUT_MS => (int) ($timeout * 1000),
            CURLOPT_NOSIGNAL => true,
            CURLOPT_WRITEFUNCTION => static function ($ch, string $chunk) use (&$read): int {
                $room = SsrfGuard::MAX_BODY_BYTES - strlen($read);
                if ($room > 0) {
                    $read .= substr($chunk, 0, $room);
                }
                // Returning the chunk's length keeps reading (and discarding) up to the timeout; enough is kept.
                return strlen($chunk);
            },
        ]);
        $start = microtime(true);
        $ok = curl_exec($handle);
        $latency = (int) ((microtime(true) - $start) * 1000);
        if ($ok === false) {
            $errno = curl_errno($handle);
            $error = curl_error($handle);
            throw new SsrfException(match ($errno) {
                CURLE_COULDNT_CONNECT, CURLE_COULDNT_RESOLVE_HOST => 'Could not connect: ' . self::short($error),
                CURLE_OPERATION_TIMEDOUT => 'The endpoint did not answer in time: ' . self::short($error),
                default => 'Request failed: ' . self::short($error),
            }, null, $latency);
        }
        $status = (int) curl_getinfo($handle, CURLINFO_RESPONSE_CODE);
        return ['status' => $status, 'body' => $read, 'latency_ms' => $latency];
    }

    private static function short(string $message): string
    {
        return mb_substr($message, 0, 300);
    }
}
