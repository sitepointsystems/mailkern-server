<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\ConfigException;

/**
 * HeldMail over PHP's curl extension, to mk-mail's internal port (MAILSERVER_URL, such as http://mk-mail:8025) with
 * the service token. The port is on the container network only, so plain http; redirects are never followed, the
 * answer is read to 64 KiB (a header summary, M6.3, stays under it), and a call takes at most 30 s (a release copies
 * one message of at most 50 MiB on the same disk).
 */
final class CurlHeldMail implements HeldMail
{
    private const int MAX_ANSWER = 65536;
    private const array PATHS = ['release' => 'release', 'delete' => 'delete', 'headers' => 'headers', 'digest' => 'digest'];

    public function __construct(
        private readonly string $baseUrl,
        #[\SensitiveParameter] private readonly string $token,
    ) {
        if (preg_match('~^https?://[a-z0-9.-]+(?::[0-9]{1,5})?$~', $baseUrl) !== 1) {
            throw new ConfigException('MAILSERVER_URL must be the mail server\'s internal address without a path, such as http://mk-mail:8025.');
        }
    }

    public function post(string $action, array $ids): array
    {
        // a digest's message as UTF-8, not \u escapes, so it stays within mk-mail's request limit (MaxDigestBody)
        $body = json_encode($ids, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE);
        $handle = curl_init();
        $read = '';
        curl_setopt_array($handle, [
            CURLOPT_URL => $this->baseUrl . '/internal/v1/quarantine/' . (self::PATHS[$action] ?? throw new \InvalidArgumentException("No such quarantine call: $action")),
            CURLOPT_POST => true,
            CURLOPT_POSTFIELDS => $body,
            CURLOPT_HTTPHEADER => ['Authorization: Bearer ' . $this->token, 'Content-Type: application/json', 'Expect:'],
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROTOCOLS => CURLPROTO_HTTP | CURLPROTO_HTTPS,
            CURLOPT_CONNECTTIMEOUT_MS => 3000,
            CURLOPT_TIMEOUT_MS => 30000,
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
        $decoded = json_decode($read, true, 5);
        if (!is_array($decoded)) {
            throw new MailServerUnavailable("The mail server answered $status without JSON.");
        }
        return ['status' => $status, 'body' => $decoded];
    }
}
