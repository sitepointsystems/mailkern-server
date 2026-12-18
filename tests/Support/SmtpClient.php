<?php

declare(strict_types=1);

namespace Mailkern\Tests\Support;

/**
 * A scripted SMTP client for the e2e suite (slice 11): one command at a time, each reply read in full (code and
 * every line of a multi-line reply), so a test asserts exactly what a mail client would see.
 */
final class SmtpClient
{
    /** @var resource */
    private $socket;

    /** @var array{code: int, text: string} the server's greeting */
    public readonly array $greeting;

    public function __construct(string $address, int $timeoutSeconds = 90)
    {
        $socket = @stream_socket_client("tcp://$address", $errno, $error, 10);
        if ($socket === false) {
            throw new \RuntimeException("No SMTP server at $address: $error ($errno)");
        }
        stream_set_timeout($socket, $timeoutSeconds);
        $this->socket = $socket;
        $this->greeting = $this->reply();
    }

    /** @return array{code: int, text: string} */
    public function send(string $line): array
    {
        fwrite($this->socket, $line . "\r\n");
        return $this->reply();
    }

    /** EHLO, then the extensions the server offers (AUTH PLAIN LOGIN, …), one per line. */
    public function ehlo(string $name = 'mailkern-e2e.example'): array
    {
        return $this->send("EHLO $name");
    }

    /**
     * STARTTLS, then the handshake (M2.8: mk-mail's submission offers AUTH only inside TLS). The run's certificate is
     * self-signed (dev-cert), so the peer is not verified, as TlsSocket does; nothing here leaves the run's network.
     *
     * @return array{code: int, text: string} the reply to STARTTLS
     */
    public function startTls(): array
    {
        $go = $this->send('STARTTLS');
        if ($go['code'] !== 220) {
            return $go;
        }
        stream_context_set_options($this->socket, ['ssl' => ['verify_peer' => false, 'verify_peer_name' => false, 'allow_self_signed' => true]]);
        if (stream_socket_enable_crypto($this->socket, true, STREAM_CRYPTO_METHOD_TLSv1_2_CLIENT | STREAM_CRYPTO_METHOD_TLSv1_3_CLIENT) !== true) {
            throw new \RuntimeException('The TLS handshake after STARTTLS failed.');
        }
        return $go;
    }

    /** @return array{code: int, text: string} */
    public function authPlain(string $user, string $password): array
    {
        return $this->send('AUTH PLAIN ' . base64_encode("\0$user\0$password"));
    }

    /** @return array{code: int, text: string} the reply to the password */
    public function authLogin(string $user, string $password): array
    {
        $this->send('AUTH LOGIN');
        $this->send(base64_encode($user));
        return $this->send(base64_encode($password));
    }

    /**
     * DATA, the message dot-stuffed as SMTP needs, and the final dot.
     *
     * @return array{code: int, text: string} the reply to the final dot: the server's verdict on the message
     */
    public function data(string $message): array
    {
        $go = $this->send('DATA');
        if ($go['code'] !== 354) {
            return $go;
        }
        $lines = preg_split('/\r\n|\n/', rtrim($message, "\r\n")) ?: [];
        $stuffed = array_map(static fn (string $l): string => str_starts_with($l, '.') ? '.' . $l : $l, $lines);
        return $this->send(implode("\r\n", $stuffed) . "\r\n.");
    }

    public function quit(): void
    {
        @fwrite($this->socket, "QUIT\r\n");
        @fclose($this->socket);
    }

    /** @return array{code: int, text: string} */
    private function reply(): array
    {
        $text = [];
        while (true) {
            $line = fgets($this->socket);
            if ($line === false) {
                $meta = stream_get_meta_data($this->socket);
                throw new \RuntimeException('The SMTP server closed the connection or did not answer' . ($meta['timed_out'] ? ' in time' : '') . '. So far: ' . implode(' | ', $text));
            }
            $line = rtrim($line, "\r\n");
            $text[] = substr($line, 4);
            if (strlen($line) < 4 || $line[3] !== '-') {
                return ['code' => (int) substr($line, 0, 3), 'text' => implode("\n", $text)];
            }
        }
    }
}
