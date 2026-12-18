<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\DomainIcons;

/**
 * LogoDevAccount on PHP's curl extension (work item #1425):
 * - only logo.dev's account address (LogoDevAccount::URL), over HTTPS, with the certificate and the host name verified;
 * - no redirect is followed, and no proxy is taken from the environment;
 * - 10 seconds at most, and the answer is cut at 16 KiB.
 * Errors name curl's error number only, never the key or the answer.
 */
final class CurlLogoDevAccount implements LogoDevAccount
{
    private const int MAX_BODY = 16 << 10;
    private const int TIMEOUT_MS = 10_000;

    /**
     * The check of a publishable key (#1480): one GET of logo.dev's own logo on img.logo.dev with the same rules, the
     * key in the token parameter only. The image is read up to 16 KiB and dropped; only the status and type are kept.
     */
    public function checkPublishable(#[\SensitiveParameter] string $key): array
    {
        $handle = curl_init();
        $url = 'https://' . self::CDN_HOST . '/' . self::CDN_CHECK_DOMAIN . '?' . http_build_query(['format' => 'jpg', 'fallback' => '404', 'token' => $key], '', '&', PHP_QUERY_RFC3986);
        curl_setopt_array($handle, [
            CURLOPT_URL => $url,
            CURLOPT_HTTPGET => true,
            CURLOPT_HTTPHEADER => ['Accept: image/jpeg', 'User-Agent: Mailkern'],
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROTOCOLS => CURLPROTO_HTTPS,
            CURLOPT_PROXY => '',
            CURLOPT_NOPROXY => '*',
            CURLOPT_SSL_VERIFYPEER => true,
            CURLOPT_SSL_VERIFYHOST => 2,
            CURLOPT_CONNECTTIMEOUT_MS => self::TIMEOUT_MS,
            CURLOPT_TIMEOUT_MS => self::TIMEOUT_MS,
            CURLOPT_NOSIGNAL => true,
            CURLOPT_WRITEFUNCTION => static fn ($ch, string $chunk): int => strlen($chunk),
        ]);
        if (curl_exec($handle) === false) {
            throw new \RuntimeException('logo.dev did not answer (curl error ' . curl_errno($handle) . ').');
        }
        $type = curl_getinfo($handle, CURLINFO_CONTENT_TYPE);
        return ['status' => (int) curl_getinfo($handle, CURLINFO_RESPONSE_CODE), 'type' => is_string($type) ? strtolower(trim(explode(';', $type)[0])) : ''];
    }

    public function get(#[\SensitiveParameter] string $key): array
    {
        $handle = curl_init();
        $read = '';
        curl_setopt_array($handle, [
            CURLOPT_URL => self::URL,
            CURLOPT_HTTPGET => true,
            CURLOPT_HTTPHEADER => ['Authorization: Bearer ' . $key, 'Accept: application/json', 'User-Agent: Mailkern'],
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROTOCOLS => CURLPROTO_HTTPS,
            CURLOPT_PROXY => '',
            CURLOPT_NOPROXY => '*',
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
            throw new \RuntimeException('logo.dev did not answer (curl error ' . curl_errno($handle) . ').');
        }
        $status = (int) curl_getinfo($handle, CURLINFO_RESPONSE_CODE);
        $body = json_decode($read, true, 8);
        return ['status' => $status, 'body' => is_array($body) && !array_is_list($body) ? $body : []];
    }
}
