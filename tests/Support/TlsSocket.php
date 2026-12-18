<?php

declare(strict_types=1);

namespace Mailkern\Tests\Support;

/**
 * The socket under the e2e suite's IMAP and POP3 clients (M4.7): TLS from the first byte, lines without their CRLF
 * and exact byte counts. The run's certificate is self-signed (dev-cert), so the peer is not verified; the clients
 * only ever reach mk-mail-e2e on the run's own network.
 */
final class TlsSocket
{
    /** @return resource */
    public static function open(string $address, int $timeoutSeconds, string $what)
    {
        $context = stream_context_create(['ssl' => ['verify_peer' => false, 'verify_peer_name' => false, 'allow_self_signed' => true]]);
        $socket = @stream_socket_client("tls://$address", $errno, $error, 10, STREAM_CLIENT_CONNECT, $context);
        if ($socket === false) {
            throw new \RuntimeException("No $what server with TLS at $address: $error ($errno)");
        }
        stream_set_timeout($socket, $timeoutSeconds);
        return $socket;
    }

    /** @param resource $socket */
    public static function line($socket): string
    {
        $line = fgets($socket);
        if ($line === false) {
            $meta = stream_get_meta_data($socket);
            throw new \RuntimeException('The server closed the connection or did not answer' . ($meta['timed_out'] ? ' in time' : '') . '.');
        }
        return rtrim($line, "\r\n");
    }

    /** @param resource $socket */
    public static function bytes($socket, int $length): string
    {
        $out = '';
        while (strlen($out) < $length) {
            $chunk = fread($socket, $length - strlen($out));
            if ($chunk === false || $chunk === '') {
                if (feof($socket) || stream_get_meta_data($socket)['timed_out']) {
                    throw new \RuntimeException("The server sent " . strlen($out) . " of $length bytes.");
                }
                continue;
            }
            $out .= $chunk;
        }
        return $out;
    }
}
