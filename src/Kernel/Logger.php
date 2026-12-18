<?php

declare(strict_types=1);

namespace Mailkern\Kernel;

/**
 * One JSON object per line on a stream (stderr in the containers, which Docker and Coolify collect).
 * Messages below the configured level are dropped. Exceptions in the context are reduced to their
 * class, message and location, never their arguments.
 */
final class Logger
{
    private const array LEVELS = ['debug' => 0, 'info' => 1, 'warning' => 2, 'error' => 3];

    /** @var resource */
    private $stream;
    private int $threshold;

    /** @param resource|null $stream */
    public function __construct(string $level = 'info', $stream = null)
    {
        if (!isset(self::LEVELS[$level])) {
            throw new ConfigException("LOG_LEVEL must be one of " . implode(', ', array_keys(self::LEVELS)) . ", got '$level'.");
        }
        $this->threshold = self::LEVELS[$level];
        $this->stream = $stream ?? fopen('php://stderr', 'wb');
    }

    /** @param array<string, mixed> $context */
    public function debug(string $message, array $context = []): void
    {
        $this->log('debug', $message, $context);
    }

    /** @param array<string, mixed> $context */
    public function info(string $message, array $context = []): void
    {
        $this->log('info', $message, $context);
    }

    /** @param array<string, mixed> $context */
    public function warning(string $message, array $context = []): void
    {
        $this->log('warning', $message, $context);
    }

    /** @param array<string, mixed> $context */
    public function error(string $message, array $context = []): void
    {
        $this->log('error', $message, $context);
    }

    /** @param array<string, mixed> $context */
    private function log(string $level, string $message, array $context): void
    {
        if (self::LEVELS[$level] < $this->threshold) {
            return;
        }
        foreach ($context as $key => $value) {
            if ($value instanceof \Throwable) {
                $context[$key] = ['class' => $value::class, 'message' => $value->getMessage(), 'at' => $value->getFile() . ':' . $value->getLine()];
            }
        }
        $line = ['time' => (new \DateTimeImmutable('now', new \DateTimeZone('UTC')))->format('Y-m-d\TH:i:s.v\Z'), 'level' => $level, 'message' => $message] + $context;
        fwrite($this->stream, Json::encode($line) . "\n");
    }
}
