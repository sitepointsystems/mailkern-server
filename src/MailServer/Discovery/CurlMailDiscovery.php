<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Discovery;

use Mailkern\Kernel\ConfigException;
use Mailkern\MailServer\MailServerUnavailable;

/**
 * MailDiscovery over PHP's curl extension, to mk-mail's internal port (MAILSERVER_URL) with the service token, as
 * CurlMailboxData: plain http on the container network, no redirect, no proxy. A search's answer is read to 8 MiB
 * (500 hits of three header texts of at most 1,000 bytes each, which JSON may write at six bytes a character) and
 * takes at most 30 s (mk-mail stops looking after 18 s); an export is passed on as it comes, never held, and takes at
 * most 58 s (mk-mail stops after 40 s and has 10 s more to write), within PHP's own 60 s.
 */
final class CurlMailDiscovery implements MailDiscovery
{
    private const int MAX_SEARCH_ANSWER = 8 << 20;
    private const int MAX_ERROR_ANSWER = 64 << 10;

    public function __construct(
        private readonly string $baseUrl,
        #[\SensitiveParameter] private readonly string $token,
    ) {
        if (preg_match('~^https?://[a-z0-9.-]+(?::[0-9]{1,5})?$~', $baseUrl) !== 1) {
            throw new ConfigException('MAILSERVER_URL must be the mail server\'s internal address without a path, such as http://mk-mail:8025.');
        }
    }

    public function search(array $body): array
    {
        $read = '';
        $tooLong = false;
        [$ok, $status, $error] = $this->post('search', $body, 30000, static function ($ch, string $chunk) use (&$read, &$tooLong): int {
            if (strlen($read) + strlen($chunk) > self::MAX_SEARCH_ANSWER) {
                $tooLong = true;
                return 0;
            }
            $read .= $chunk;
            return strlen($chunk);
        });
        if ($tooLong) {
            throw new MailServerUnavailable('The mail server answered more than ' . self::MAX_SEARCH_ANSWER . ' bytes.');
        }
        if (!$ok) {
            throw new MailServerUnavailable('The mail server did not answer: ' . substr($error, 0, 200));
        }
        $decoded = json_decode($read, true, 16);
        if (!is_array($decoded)) {
            throw new MailServerUnavailable("The mail server answered $status without JSON.");
        }
        return ['status' => $status, 'body' => $decoded];
    }

    public function export(array $body, \Closure $begin, \Closure $write): array
    {
        $began = false;
        $bytes = 0;
        $other = '';
        $stopped = false;
        [$ok, $status, $error] = $this->post('export', $body, 58000, static function ($ch, string $chunk) use (&$began, &$bytes, &$other, &$stopped, $begin, $write): int {
            if ((int) curl_getinfo($ch, CURLINFO_RESPONSE_CODE) !== 200) {
                if (strlen($other) + strlen($chunk) > self::MAX_ERROR_ANSWER) {
                    return 0;
                }
                $other .= $chunk;
                return strlen($chunk);
            }
            if (!$began) {
                $began = true;
                $begin();
            }
            $bytes += strlen($chunk);
            if (!$write($chunk)) {
                $stopped = true;
                return 0;
            }
            return strlen($chunk);
        });
        if (!$began) {
            if (!$ok && $other === '') {
                throw new MailServerUnavailable('The mail server did not answer: ' . substr($error, 0, 200));
            }
            $decoded = json_decode($other, true, 16);
            return ['status' => $status === 200 ? 502 : $status, 'body' => is_array($decoded) ? $decoded : [], 'bytes' => 0, 'complete' => false];
        }
        return ['status' => 200, 'body' => [], 'bytes' => $bytes, 'complete' => $ok && !$stopped];
    }

    /**
     * Posts the body to /internal/v1/discovery/{call}, giving each chunk of the answer to $receive.
     *
     * @param array<string, mixed> $body
     * @param \Closure(\CurlHandle, string): int $receive
     * @return array{0: bool, 1: int, 2: string} whether the transfer ended well, the status, curl's error
     */
    private function post(string $call, array $body, int $timeoutMs, \Closure $receive): array
    {
        $json = json_encode($body, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE);
        $handle = curl_init();
        curl_setopt_array($handle, [
            CURLOPT_URL => $this->baseUrl . '/internal/v1/discovery/' . $call,
            CURLOPT_POST => true,
            CURLOPT_POSTFIELDS => $json,
            CURLOPT_HTTPHEADER => ['Authorization: Bearer ' . $this->token, 'Content-Type: application/json', 'Expect:'],
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROXY => '',
            CURLOPT_PROTOCOLS => CURLPROTO_HTTP | CURLPROTO_HTTPS,
            CURLOPT_CONNECTTIMEOUT_MS => 3000,
            CURLOPT_TIMEOUT_MS => $timeoutMs,
            CURLOPT_NOSIGNAL => true,
            CURLOPT_WRITEFUNCTION => $receive,
        ]);
        $ok = curl_exec($handle);
        return [$ok !== false, (int) curl_getinfo($handle, CURLINFO_RESPONSE_CODE), curl_error($handle)];
    }
}
