<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\ConfigException;

/**
 * MailServerHealth over PHP's curl extension, at MAILSERVER_URL (such as http://mk-mail:8025), as CurlHeldMail: plain
 * http on the container network, no redirects, the answer read to 16 KiB, and short limits (1 s to connect, 3 s in
 * all), because a page waits for it and an absent mail server must cost little.
 */
final class CurlMailServerHealth implements MailServerHealth
{
    private const int MAX_ANSWER = 16384;

    public function __construct(private readonly string $baseUrl)
    {
        if (preg_match('~^https?://[a-z0-9.-]+(?::[0-9]{1,5})?$~', $baseUrl) !== 1) {
            throw new ConfigException('MAILSERVER_URL must be the mail server\'s internal address without a path, such as http://mk-mail:8025.');
        }
    }

    public function health(): array
    {
        $handle = curl_init();
        $read = '';
        curl_setopt_array($handle, [
            CURLOPT_URL => $this->baseUrl . '/healthz',
            CURLOPT_HTTPGET => true,
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROTOCOLS => CURLPROTO_HTTP | CURLPROTO_HTTPS,
            CURLOPT_CONNECTTIMEOUT_MS => 1000,
            CURLOPT_TIMEOUT_MS => 3000,
            CURLOPT_NOSIGNAL => true,
            CURLOPT_WRITEFUNCTION => static function ($ch, string $chunk) use (&$read): int {
                $read .= substr($chunk, 0, max(0, self::MAX_ANSWER - strlen($read)));
                return strlen($chunk);
            },
        ]);
        $ok = curl_exec($handle);
        $status = (int) curl_getinfo($handle, CURLINFO_RESPONSE_CODE);
        if ($ok === false) {
            throw new MailServerUnavailable('The mail server did not answer: ' . substr(curl_error($handle), 0, 200));
        }
        $decoded = json_decode($read, true, 6);
        if ($status !== 200 || !is_array($decoded)) {
            throw new MailServerUnavailable("The mail server's health answered $status without a JSON object.");
        }
        return $decoded;
    }
}
