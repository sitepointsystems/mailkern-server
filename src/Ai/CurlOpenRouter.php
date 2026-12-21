<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ai;

/**
 * OpenRouter on PHP's curl extension (work item #1465):
 * - only OpenRouter's key, model list and chat addresses (OpenRouter::KEY_URL, ::MODELS_URL, ::CHAT_URLS), over HTTPS,
 *   with the certificate and the host name verified;
 * - no redirect is followed, and no proxy is taken from the environment;
 * - 10 seconds at most; the key's answer is cut at 16 KiB and the model list at 8 MiB.
 * Errors name curl's error number only, never the key or the answer.
 */
final class CurlOpenRouter implements OpenRouter
{
    private const int MAX_KEY_BODY = 16 << 10;
    private const int MAX_MODELS_BODY = 8 << 20;
    private const int TIMEOUT_MS = 10_000;
    private const int CHAT_TIMEOUT_MS = 60_000;
    private const int MAX_CHAT_BODY = 1 << 20;

    public function key(#[\SensitiveParameter] string $key): array
    {
        return $this->get(self::KEY_URL, ['Authorization: Bearer ' . $key], self::MAX_KEY_BODY, 8);
    }

    public function models(): array
    {
        return $this->get(self::MODELS_URL, [], self::MAX_MODELS_BODY, 16);
    }

    /**
     * A chat completion (#1466): POST to the region's address only, 60 seconds at most, the answer cut at 1 MiB, never
     * retried. Neither the key nor the request nor the answer is logged or put into an exception.
     */
    public function chat(#[\SensitiveParameter] string $key, string $region, #[\SensitiveParameter] array $request): array
    {
        $url = self::CHAT_URLS[$region] ?? throw new \InvalidArgumentException('No OpenRouter address for this region.');
        $handle = curl_init();
        $read = '';
        $retryAfter = null;
        curl_setopt_array($handle, [
            CURLOPT_URL => $url,
            CURLOPT_POST => true,
            CURLOPT_POSTFIELDS => json_encode($request, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE),
            CURLOPT_HTTPHEADER => ['Authorization: Bearer ' . $key, 'Content-Type: application/json', 'Accept: application/json', 'User-Agent: Mailkern', 'X-Title: Mailkern'],
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROTOCOLS => CURLPROTO_HTTPS,
            CURLOPT_PROXY => '',
            CURLOPT_NOPROXY => '*',
            CURLOPT_SSL_VERIFYPEER => true,
            CURLOPT_SSL_VERIFYHOST => 2,
            CURLOPT_CONNECTTIMEOUT_MS => self::TIMEOUT_MS,
            CURLOPT_TIMEOUT_MS => self::CHAT_TIMEOUT_MS,
            CURLOPT_NOSIGNAL => true,
            CURLOPT_HEADERFUNCTION => static function ($ch, string $line) use (&$retryAfter): int {
                if (preg_match('/\Aretry-after:\s*(\d{1,6})\s*\z/i', $line, $m) === 1) {
                    $retryAfter = (int) $m[1];
                }
                return strlen($line);
            },
            CURLOPT_WRITEFUNCTION => static function ($ch, string $chunk) use (&$read): int {
                $room = self::MAX_CHAT_BODY - strlen($read);
                if ($room > 0) {
                    $read .= substr($chunk, 0, $room);
                }
                return strlen($chunk);
            },
        ]);
        if (curl_exec($handle) === false) {
            // curl's error number is the code too, so AssistService can tell a timeout from no connection (#1680)
            throw new \RuntimeException('OpenRouter did not answer (curl error ' . curl_errno($handle) . ').', curl_errno($handle));
        }
        $status = (int) curl_getinfo($handle, CURLINFO_RESPONSE_CODE);
        $body = json_decode($read, true, 32);
        return ['status' => $status, 'body' => is_array($body) && !array_is_list($body) ? $body : [], 'retry_after' => $retryAfter];
    }

    /**
     * @param list<string> $headers
     * @return array{status: int, body: array<string, mixed>}
     */
    private function get(string $url, #[\SensitiveParameter] array $headers, int $max, int $depth): array
    {
        $handle = curl_init();
        $read = '';
        curl_setopt_array($handle, [
            CURLOPT_URL => $url,
            CURLOPT_HTTPGET => true,
            CURLOPT_HTTPHEADER => [...$headers, 'Accept: application/json', 'User-Agent: Mailkern'],
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROTOCOLS => CURLPROTO_HTTPS,
            CURLOPT_PROXY => '',
            CURLOPT_NOPROXY => '*',
            CURLOPT_SSL_VERIFYPEER => true,
            CURLOPT_SSL_VERIFYHOST => 2,
            CURLOPT_CONNECTTIMEOUT_MS => self::TIMEOUT_MS,
            CURLOPT_TIMEOUT_MS => self::TIMEOUT_MS,
            CURLOPT_NOSIGNAL => true,
            CURLOPT_WRITEFUNCTION => static function ($ch, string $chunk) use (&$read, $max): int {
                $room = $max - strlen($read);
                if ($room > 0) {
                    $read .= substr($chunk, 0, $room);
                }
                return strlen($chunk);
            },
        ]);
        if (curl_exec($handle) === false) {
            throw new \RuntimeException('OpenRouter did not answer (curl error ' . curl_errno($handle) . ').');
        }
        $status = (int) curl_getinfo($handle, CURLINFO_RESPONSE_CODE);
        $body = json_decode($read, true, $depth);
        return ['status' => $status, 'body' => is_array($body) && !array_is_list($body) ? $body : []];
    }
}
