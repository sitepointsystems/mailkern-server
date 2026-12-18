<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\ConfigException;

/**
 * MailboxData over PHP's curl extension, to mk-mail's internal port (MAILSERVER_URL, such as http://mk-mail:8025)
 * with the service token, as CurlHeldMail. The port is on the container network only, so plain http; redirects are
 * never followed; the answer is read to 4 MiB (a list of at most 1,000 event instances or 200 contacts stays well
 * under it, and anything longer is refused rather than cut), and to 16 MiB for a list of todos or comments (200
 * comments of 16 KiB are 3.2 MiB, and JSON may write each character as two); a call takes at most 30 s, the import of a calendar or
 * contacts file 55 s (a file of 10 MiB holds thousands of objects; PHP's own limit is 60 s).
 */
final class CurlMailboxData implements MailboxData
{
    private const int MAX_ANSWER = 4 << 20;
    private const int MAX_LONG_ANSWER = 16 << 20;
    private const array LONG_CALLS = ['todos/list', 'todos/tags', 'todo-comments/list'];
    private const array SLOW_CALLS = ['calendars/import', 'contacts/import'];

    public function __construct(
        private readonly string $baseUrl,
        #[\SensitiveParameter] private readonly string $token,
    ) {
        if (preg_match('~^https?://[a-z0-9.-]+(?::[0-9]{1,5})?$~', $baseUrl) !== 1) {
            throw new ConfigException('MAILSERVER_URL must be the mail server\'s internal address without a path, such as http://mk-mail:8025.');
        }
    }

    public function post(string $call, #[\SensitiveParameter] array $body): array
    {
        if (!in_array($call, self::CALLS, true) && preg_match(self::EXT_CALL, $call) !== 1) {
            throw new \InvalidArgumentException("No such mailbox data call: $call");
        }
        $json = json_encode($body, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE);
        $handle = curl_init();
        $read = '';
        $tooLong = false;
        $max = in_array($call, self::LONG_CALLS, true) ? self::MAX_LONG_ANSWER : self::MAX_ANSWER;
        curl_setopt_array($handle, [
            CURLOPT_URL => $this->baseUrl . '/internal/v1/' . $call,
            CURLOPT_POST => true,
            CURLOPT_POSTFIELDS => $json,
            CURLOPT_HTTPHEADER => ['Authorization: Bearer ' . $this->token, 'Content-Type: application/json', 'Expect:'],
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROTOCOLS => CURLPROTO_HTTP | CURLPROTO_HTTPS,
            CURLOPT_CONNECTTIMEOUT_MS => 3000,
            CURLOPT_TIMEOUT_MS => in_array($call, self::SLOW_CALLS, true) ? 55000 : 30000,
            CURLOPT_NOSIGNAL => true,
            CURLOPT_WRITEFUNCTION => static function ($ch, string $chunk) use (&$read, &$tooLong, $max): int {
                if (strlen($read) + strlen($chunk) > $max) {
                    $tooLong = true;
                    return 0; // stops the transfer
                }
                $read .= $chunk;
                return strlen($chunk);
            },
        ]);
        $ok = curl_exec($handle);
        $status = (int) curl_getinfo($handle, CURLINFO_RESPONSE_CODE);
        if ($tooLong) {
            throw new MailServerUnavailable('The mail server answered more than ' . $max . ' bytes.');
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
