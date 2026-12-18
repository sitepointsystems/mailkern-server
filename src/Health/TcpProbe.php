<?php

declare(strict_types=1);

namespace Mailkern\Health;

/**
 * Whether something accepts TCP connections on host:port. Core PHP streams only, so the container
 * health check needs no sockets extension. A refused or timed-out connect is false.
 */
final class TcpProbe
{
    public static function accepts(string $host, int $port, float $timeoutSeconds = 2.0): bool
    {
        $errno = 0;
        $errstr = '';
        $stream = @stream_socket_client("tcp://{$host}:{$port}", $errno, $errstr, $timeoutSeconds);
        if ($stream === false) {
            return false;
        }
        fclose($stream);
        return true;
    }

    /** @return array{0: string, 1: int} */
    public static function parseTarget(string $target): array
    {
        if (preg_match('/^([A-Za-z0-9.\-]+|\[[0-9a-fA-F:]+\]):(\d{1,5})$/', $target, $m) !== 1 || (int) $m[2] < 1 || (int) $m[2] > 65535) {
            throw new \InvalidArgumentException("Expected host:port, got '$target'.");
        }
        return [$m[1], (int) $m[2]];
    }
}
