<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Webhooks\SsrfException;
use Mailkern\Webhooks\SsrfGuard;

/**
 * AutoconfigHttp on PHP's curl extension, with the webhook client's safety (CurlWebhookHttp): pinned to the checked
 * address with CURLOPT_RESOLVE, https only, the certificate verified, no redirect followed, the answer cut at
 * SsrfGuard::MAX_BODY_BYTES.
 */
final class CurlAutoconfigHttp implements AutoconfigHttp
{
    public function get(string $url, string $host, int $port, string $ip, float $timeout): array
    {
        $handle = curl_init();
        $read = '';
        $location = null;
        curl_setopt_array($handle, [
            CURLOPT_URL => $url,
            CURLOPT_HTTPGET => true,
            CURLOPT_HTTPHEADER => ['Accept: application/xml, text/xml'],
            CURLOPT_RESOLVE => [sprintf('%s:%d:%s', $host, $port, str_contains($ip, ':') ? '[' . $ip . ']' : $ip)],
            // a proxy from the environment would resolve the name itself, past the check
            CURLOPT_PROXY => '',
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROTOCOLS => CURLPROTO_HTTPS,
            CURLOPT_SSL_VERIFYPEER => true,
            CURLOPT_SSL_VERIFYHOST => 2,
            CURLOPT_CONNECTTIMEOUT_MS => max(1, (int) ($timeout * 1000)),
            CURLOPT_TIMEOUT_MS => max(1, (int) ($timeout * 1000)),
            CURLOPT_NOSIGNAL => true,
            CURLOPT_HEADERFUNCTION => static function ($ch, string $line) use (&$location): int {
                if (stripos($line, 'location:') === 0) {
                    $location = trim(substr($line, strlen('location:')));
                }
                return strlen($line);
            },
            CURLOPT_WRITEFUNCTION => static function ($ch, string $chunk) use (&$read): int {
                $room = SsrfGuard::MAX_BODY_BYTES - strlen($read);
                if ($room > 0) {
                    $read .= substr($chunk, 0, $room);
                }
                return strlen($chunk);
            },
        ]);
        if (curl_exec($handle) === false) {
            throw new SsrfException('The domain did not answer: ' . mb_substr(curl_error($handle), 0, 300));
        }
        return ['status' => (int) curl_getinfo($handle, CURLINFO_RESPONSE_CODE), 'body' => $read, 'location' => $location];
    }
}
