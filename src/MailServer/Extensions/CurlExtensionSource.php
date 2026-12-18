<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Extensions;

use Mailkern\Kernel\ConfigException;
use Mailkern\MailServer\MailServerUnavailable;

/**
 * The extension list over PHP's curl extension, from mk-mail's internal port (MAILSERVER_URL) with the service token,
 * as CurlMailboxData: plain http on the container network, no redirects, at most 64 KiB, 3 s to connect and 5 s in
 * all, so a page never waits long for it.
 */
final class CurlExtensionSource implements ExtensionSource
{
    private const int MAX_ANSWER = 64 << 10;

    public function __construct(
        private readonly string $baseUrl,
        #[\SensitiveParameter] private readonly string $token,
    ) {
        if (preg_match('~^https?://[a-z0-9.-]+(?::[0-9]{1,5})?$~', $baseUrl) !== 1) {
            throw new ConfigException('MAILSERVER_URL must be the mail server\'s internal address without a path, such as http://mk-mail:8025.');
        }
    }

    public function fetch(): array
    {
        $handle = curl_init();
        $read = '';
        $tooLong = false;
        curl_setopt_array($handle, [
            CURLOPT_URL => $this->baseUrl . '/internal/v1/extensions',
            CURLOPT_HTTPGET => true,
            CURLOPT_HTTPHEADER => ['Authorization: Bearer ' . $this->token, 'Accept: application/json'],
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROTOCOLS => CURLPROTO_HTTP | CURLPROTO_HTTPS,
            CURLOPT_CONNECTTIMEOUT_MS => 3000,
            CURLOPT_TIMEOUT_MS => 5000,
            CURLOPT_NOSIGNAL => true,
            CURLOPT_WRITEFUNCTION => static function ($ch, string $chunk) use (&$read, &$tooLong): int {
                if (strlen($read) + strlen($chunk) > self::MAX_ANSWER) {
                    $tooLong = true;
                    return 0;
                }
                $read .= $chunk;
                return strlen($chunk);
            },
        ]);
        $ok = curl_exec($handle);
        $status = (int) curl_getinfo($handle, CURLINFO_RESPONSE_CODE);
        if ($tooLong) {
            throw new MailServerUnavailable('The mail server\'s extension list is longer than ' . self::MAX_ANSWER . ' bytes.');
        }
        if ($ok === false) {
            throw new MailServerUnavailable('The mail server did not answer: ' . substr(curl_error($handle), 0, 200));
        }
        $decoded = json_decode($read, true, 16);
        if (!is_array($decoded)) {
            throw new MailServerUnavailable("The mail server answered $status without JSON.");
        }
        return ['status' => $status, 'body' => $decoded];
    }
}
