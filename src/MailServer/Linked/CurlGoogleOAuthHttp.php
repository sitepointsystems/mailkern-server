<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

/**
 * GoogleOAuthHttp on PHP's curl extension (work item #1036):
 * - HTTPS only, with the certificate and the host name verified.
 * - Only Google's own token address (GoogleOAuth::TOKEN_URL) is taken, so a URL cannot be pointed elsewhere.
 * - No redirect is followed.
 * - 10 seconds at most, and the answer is cut at 64 KiB.
 * Errors name curl's error number only, never the form or the answer.
 */
final class CurlGoogleOAuthHttp implements GoogleOAuthHttp
{
    private const int MAX_BODY = 64 << 10;
    private const int TIMEOUT_MS = 10_000;

    public function post(string $url, #[\SensitiveParameter] array $form): array
    {
        if ($url !== GoogleOAuth::TOKEN_URL) {
            throw new \RuntimeException('Only Google\'s token address is called.');
        }
        $handle = curl_init();
        $read = '';
        curl_setopt_array($handle, [
            CURLOPT_URL => $url,
            CURLOPT_POST => true,
            CURLOPT_POSTFIELDS => http_build_query($form, '', '&', PHP_QUERY_RFC3986),
            CURLOPT_HTTPHEADER => ['Content-Type: application/x-www-form-urlencoded', 'Accept: application/json', 'User-Agent: Mailkern'],
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROTOCOLS => CURLPROTO_HTTPS,
            CURLOPT_SSL_VERIFYPEER => true,
            CURLOPT_SSL_VERIFYHOST => 2,
            CURLOPT_CONNECTTIMEOUT_MS => self::TIMEOUT_MS,
            CURLOPT_TIMEOUT_MS => self::TIMEOUT_MS,
            CURLOPT_NOSIGNAL => true,
            CURLOPT_WRITEFUNCTION => static function ($ch, string $chunk) use (&$read): int {
                $room = self::MAX_BODY - strlen($read);
                if ($room > 0) {
                    $read .= substr($chunk, 0, $room);
                }
                return strlen($chunk);
            },
        ]);
        if (curl_exec($handle) === false) {
            throw new \RuntimeException('Google\'s token endpoint did not answer (curl error ' . curl_errno($handle) . ').');
        }
        $status = (int) curl_getinfo($handle, CURLINFO_RESPONSE_CODE);
        $body = json_decode($read, true, 8);
        return ['status' => $status, 'body' => is_array($body) && !array_is_list($body) ? $body : []];
    }
}
