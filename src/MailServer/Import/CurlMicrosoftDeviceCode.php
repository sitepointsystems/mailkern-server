<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

/**
 * MicrosoftDeviceCode on PHP's curl extension:
 * - HTTPS only, with the certificate and the host name verified, to Microsoft's own sign-in host.
 * - The tenant is the one part of the address that comes from a person; Microsoft365App holds it to letters, digits,
 *   dots and hyphens.
 * - No redirect is followed. 10 seconds at most, and the answer is cut at 64 KiB.
 */
final class CurlMicrosoftDeviceCode implements MicrosoftDeviceCode
{
    private const int MAX_BODY = 64 << 10;
    private const int TIMEOUT_MS = 10_000;

    public function ask(Microsoft365App $app): array
    {
        $handle = curl_init();
        $read = '';
        curl_setopt_array($handle, [
            CURLOPT_URL => 'https://' . self::HOST . '/' . rawurlencode($app->tenant ?? self::ANY_TENANT) . '/oauth2/v2.0/devicecode',
            CURLOPT_POST => true,
            CURLOPT_POSTFIELDS => http_build_query(['client_id' => $app->clientId, 'scope' => self::SCOPE], '', '&', PHP_QUERY_RFC3986),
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
            throw new \RuntimeException('Microsoft did not answer (curl error ' . curl_errno($handle) . ').');
        }
        $body = json_decode($read, true, 8);
        return ['status' => (int) curl_getinfo($handle, CURLINFO_RESPONSE_CODE), 'body' => is_array($body) && !array_is_list($body) ? $body : []];
    }
}
