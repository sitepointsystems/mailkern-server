<?php

declare(strict_types=1);

namespace Mailkern\Tests\Support;

/**
 * A JMAP client for the mail server's e2e suite (M4.7), as the proxy in front of mk-mail forwards a client: plain HTTP
 * to the JMAP listener with X-Forwarded-Proto: https and Basic authentication. HTTP/1.0 with the connection closed
 * after each answer, so a body is all the bytes up to the end, exactly as sent.
 */
final class JmapClient
{
    public const array USING = ['urn:ietf:params:jmap:core', 'urn:ietf:params:jmap:mail'];

    public function __construct(private readonly string $address, private readonly string $user, private readonly string $password)
    {
    }

    /** The same server as another mailbox. */
    public function as(string $user, string $password): self
    {
        return new self($this->address, $user, $password);
    }

    /**
     * One request; the CalDAV tests use it for the CalDAV listener too, which the proxy forwards the same way.
     *
     * @param array<string, string> $extraHeaders such as Depth for WebDAV
     * @return array{status: int, headers: array<string, string>, body: string} header names in lower case
     */
    public function request(string $method, string $path, string $body = '', string $contentType = 'application/json', array $extraHeaders = []): array
    {
        $socket = @stream_socket_client("tcp://{$this->address}", $errno, $error, 10);
        if ($socket === false) {
            throw new \RuntimeException("No HTTP server at {$this->address}: $error ($errno)");
        }
        stream_set_timeout($socket, 30);
        $head = "$method $path HTTP/1.0\r\nHost: {$this->address}\r\nX-Forwarded-Proto: https\r\n"
            . 'Authorization: Basic ' . base64_encode("{$this->user}:{$this->password}") . "\r\n";
        foreach ($extraHeaders as $name => $value) {
            $head .= "$name: $value\r\n";
        }
        if ($body !== '') {
            $head .= "Content-Type: $contentType\r\nContent-Length: " . strlen($body) . "\r\n";
        }
        fwrite($socket, "$head\r\n$body");
        $raw = (string) stream_get_contents($socket);
        fclose($socket);
        $split = strpos($raw, "\r\n\r\n");
        if ($split === false || preg_match('#^HTTP/1\.[01] (\d{3})#', $raw, $m) !== 1) {
            throw new \RuntimeException('Not an HTTP answer: ' . substr($raw, 0, 200));
        }
        $headers = [];
        foreach (array_slice(explode("\r\n", substr($raw, 0, $split)), 1) as $line) {
            $pair = explode(':', $line, 2);
            if (count($pair) === 2) {
                $headers[strtolower(trim($pair[0]))] = trim($pair[1]);
            }
        }
        return ['status' => (int) $m[1], 'headers' => $headers, 'body' => substr($raw, $split + 4)];
    }

    /** @return array<string, mixed> the session object; an empty array when the login is refused */
    public function session(): array
    {
        $r = $this->request('GET', '/.well-known/jmap');
        return $r['status'] === 200 ? (array) json_decode($r['body'], true, flags: JSON_THROW_ON_ERROR) : [];
    }

    /**
     * One API request; the method responses in order, each [name, arguments, call id].
     *
     * @param list<array{0: string, 1: array<string, mixed>, 2: string}> $calls
     * @return list<array{0: string, 1: array<string, mixed>, 2: string}>
     */
    public function call(array $calls): array
    {
        $r = $this->request('POST', '/jmap/api', json_encode(['using' => self::USING, 'methodCalls' => $calls], JSON_THROW_ON_ERROR));
        if ($r['status'] !== 200) {
            throw new \RuntimeException("JMAP API answered {$r['status']}: {$r['body']}");
        }
        return json_decode($r['body'], true, flags: JSON_THROW_ON_ERROR)['methodResponses'];
    }

    /** The account id of a mailbox: "m" and its store id without hyphens (mailserver/internal/jmapd). */
    public static function accountId(string $storeId): string
    {
        return 'm' . str_replace('-', '', $storeId);
    }
}
