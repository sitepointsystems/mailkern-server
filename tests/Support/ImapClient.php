<?php

declare(strict_types=1);

namespace Mailkern\Tests\Support;

/**
 * A scripted IMAP client for the mail server's e2e suite (M4.7): implicit TLS (IMAPS), one tagged command at a time,
 * every untagged line and every literal of its answer kept as the server sent them. The test certificate is
 * self-signed (dev-cert), so the peer is not verified; nothing here leaves the run's own network.
 */
final class ImapClient
{
    /** @var resource */
    private $socket;
    private int $tag = 0;
    public readonly string $greeting;

    public function __construct(string $address, int $timeoutSeconds = 30)
    {
        $this->socket = TlsSocket::open($address, $timeoutSeconds, 'IMAP');
        $this->greeting = TlsSocket::line($this->socket);
    }

    /**
     * Sends one command and reads up to its tagged answer.
     *
     * @return array{status: string, text: string, untagged: list<string>, literals: list<string>}
     */
    public function command(string $command): array
    {
        $tag = 'a' . (++$this->tag);
        fwrite($this->socket, "$tag $command\r\n");
        $untagged = [];
        $literals = [];
        while (true) {
            $line = TlsSocket::line($this->socket);
            // A line that ends in {n} goes on after n bytes of literal; the literal is kept apart, exactly.
            while (preg_match('/\{(\d+)\}$/', $line, $m) === 1) {
                $literals[] = TlsSocket::bytes($this->socket, (int) $m[1]);
                $line .= TlsSocket::line($this->socket);
            }
            if (str_starts_with($line, "$tag ")) {
                $rest = explode(' ', substr($line, strlen($tag) + 1), 2);
                return ['status' => $rest[0], 'text' => $rest[1] ?? '', 'untagged' => $untagged, 'literals' => $literals];
            }
            $untagged[] = $line;
        }
    }

    /** @return array{status: string, text: string, untagged: list<string>, literals: list<string>} */
    public function login(string $user, string $password): array
    {
        return $this->command('LOGIN ' . self::quoted($user) . ' ' . self::quoted($password));
    }

    public function logout(): void
    {
        @fwrite($this->socket, "z LOGOUT\r\n");
        @fclose($this->socket);
    }

    private static function quoted(string $s): string
    {
        return '"' . addcslashes($s, '"\\') . '"';
    }
}
