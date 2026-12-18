<?php

declare(strict_types=1);

namespace Mailkern\MailServer\ClientSetup;

use Mailkern\Kernel\ConfigException;

/**
 * ProfileSigner over PHP's curl extension, to mk-mail's internal port (MAILSERVER_URL) with the service token, as
 * CurlMailboxData: plain http on the container network, no redirects, the answer read to 1 MiB, at most 10 s. Any
 * answer but 200 with a body, or no answer, is "not signed now" (null), never an error for the person waiting.
 */
final class CurlProfileSigner implements ProfileSigner
{
    public const string PATH = '/internal/v1/profiles/sign';
    private const int MAX_ANSWER = 1 << 20;

    public function __construct(
        private readonly string $baseUrl,
        #[\SensitiveParameter] private readonly string $token,
    ) {
        if (preg_match('~^https?://[a-z0-9.-]+(?::[0-9]{1,5})?$~', $baseUrl) !== 1) {
            throw new ConfigException('MAILSERVER_URL must be the mail server\'s internal address without a path, such as http://mk-mail:8025.');
        }
    }

    public function sign(string $profile): ?string
    {
        $handle = curl_init();
        $read = '';
        $tooLong = false;
        curl_setopt_array($handle, [
            CURLOPT_URL => $this->baseUrl . self::PATH,
            CURLOPT_POST => true,
            CURLOPT_POSTFIELDS => $profile,
            CURLOPT_HTTPHEADER => ['Authorization: Bearer ' . $this->token, 'Content-Type: application/xml', 'Expect:'],
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROTOCOLS => CURLPROTO_HTTP | CURLPROTO_HTTPS,
            CURLOPT_CONNECTTIMEOUT_MS => 3000,
            CURLOPT_TIMEOUT_MS => 10000,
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
        if ($ok === false || $tooLong || $status !== 200 || $read === '') {
            return null;
        }
        return $read;
    }
}
