<?php

declare(strict_types=1);

namespace Mailkern\Tests\Support;

/**
 * A scripted POP3 client for the mail server's e2e suite (M4.7): implicit TLS (POP3S), one command at a time. A
 * multi-line answer comes back with the byte-stuffing undone and every CRLF kept, so it is the message's bytes.
 */
final class Pop3Client
{
    /** @var resource */
    private $socket;
    public readonly string $greeting;

    public function __construct(string $address, int $timeoutSeconds = 30)
    {
        $this->socket = TlsSocket::open($address, $timeoutSeconds, 'POP3');
        $this->greeting = TlsSocket::line($this->socket);
    }

    /** The first line of the answer, "+OK …" or "-ERR …". */
    public function command(string $command): string
    {
        fwrite($this->socket, "$command\r\n");
        return TlsSocket::line($this->socket);
    }

    /**
     * A command with a multi-line answer (RETR, LIST, UIDL): its first line and, after +OK, the lines up to the final
     * dot, unstuffed.
     *
     * @return array{status: string, body: string}
     */
    public function multiline(string $command): array
    {
        $status = $this->command($command);
        if (!str_starts_with($status, '+OK')) {
            return ['status' => $status, 'body' => ''];
        }
        $body = '';
        while (($line = TlsSocket::line($this->socket)) !== '.') {
            $body .= (str_starts_with($line, '.') ? substr($line, 1) : $line) . "\r\n";
        }
        return ['status' => $status, 'body' => $body];
    }

    public function quit(): void
    {
        @fwrite($this->socket, "QUIT\r\n");
        @fclose($this->socket);
    }
}
