<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/**
 * HTTP over PHP's own stream wrapper, so the script needs no extension beyond openssl and no package. TLS
 * certificates and host names are verified; redirects are not followed; every status comes back as an answer.
 */
final class StreamHttp implements Http
{
    public function __construct(private readonly int $timeoutSeconds = 30)
    {
    }

    public function request(string $method, string $url, array $headers, ?string $body): HttpReply
    {
        $context = stream_context_create([
            'http' => [
                'method' => $method,
                'header' => array_merge($headers, ['Connection: close']),
                'content' => $body ?? '',
                'ignore_errors' => true,
                'follow_location' => 0,
                'max_redirects' => 1,
                'timeout' => $this->timeoutSeconds,
                'protocol_version' => 1.1,
            ],
            'ssl' => ['verify_peer' => true, 'verify_peer_name' => true],
        ]);
        error_clear_last();
        $answer = @file_get_contents($url, false, $context);
        $lines = http_get_last_response_headers() ?? [];
        if ($answer === false || $lines === []) {
            $error = error_get_last();
            throw new HttpFailed('No answer from ' . $url . ($error === null ? '' : ': ' . $error['message']));
        }
        $status = 0;
        foreach ($lines as $line) {
            if (preg_match('#^HTTP/\S+\s+(\d{3})#', $line, $m) === 1) {
                $status = (int) $m[1];
            }
        }
        if ($status === 0) {
            throw new HttpFailed('No HTTP status line from ' . $url);
        }

        return new HttpReply($status, $answer);
    }
}
