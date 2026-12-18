<?php

declare(strict_types=1);

namespace Mailkern\Health;

use Mailkern\Db\Connection;
use Mailkern\Db\Migrator;

/**
 * What GET /healthz reports: the database answers and has every migration applied, and Redis answers.
 * Errors are reported by class and a short reason, never with connection details or credentials.
 */
final class HealthCheck
{
    /** @param \Closure(): \Redis $redis connects (and authenticates) on call; throws when it cannot */
    public function __construct(
        private readonly Connection $db,
        private readonly Migrator $migrator,
        private readonly \Closure $redis,
    ) {
    }

    /** @return array{ok: bool, checks: array<string, array<string, mixed>>} */
    public function run(): array
    {
        $checks = ['database' => $this->database(), 'redis' => $this->redis()];
        $ok = true;
        foreach ($checks as $check) {
            $ok = $ok && $check['ok'] === true;
        }
        return ['ok' => $ok, 'checks' => $checks];
    }

    /** @return array<string, mixed> */
    private function database(): array
    {
        $started = microtime(true);
        try {
            $this->db->value('SELECT 1');
            $pending = $this->migrator->pending();
            $applied = array_keys($this->migrator->applied());
            sort($applied);
            return [
                'ok' => $pending === [],
                'ms' => self::ms($started),
                'schema_version' => $applied === [] ? null : end($applied),
                'pending_migrations' => $pending,
            ];
        } catch (\Throwable $e) {
            $this->db->disconnect();
            return ['ok' => false, 'ms' => self::ms($started), 'error' => self::reason($e)];
        }
    }

    /** @return array<string, mixed> */
    private function redis(): array
    {
        $started = microtime(true);
        try {
            $pong = ($this->redis)()->ping();
            return ['ok' => $pong === true || $pong === '+PONG' || $pong === 'PONG', 'ms' => self::ms($started)];
        } catch (\Throwable $e) {
            return ['ok' => false, 'ms' => self::ms($started), 'error' => self::reason($e)];
        }
    }

    private static function ms(float $started): int
    {
        return (int) round((microtime(true) - $started) * 1000);
    }

    /** The exception class and its SQLSTATE or code: enough to act on, nothing that leaks a host or password. */
    private static function reason(\Throwable $e): string
    {
        $short = substr(strrchr('\\' . $e::class, '\\') ?: $e::class, 1);
        $code = $e instanceof \PDOException ? (string) ($e->errorInfo[1] ?? $e->getCode()) : (string) $e->getCode();
        return $short . ($code !== '' && $code !== '0' ? " ($code)" : '');
    }
}
