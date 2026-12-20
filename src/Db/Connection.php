<?php

declare(strict_types=1);

namespace Mailkern\Db;

use Mailkern\Kernel\Clock;

/**
 * Thin PDO wrapper, copied from HeySender (Db/Connection). Prepared statements only, UTC session time
 * zone, strict SQL mode, nested transactions through savepoints. Repositories build on this; nothing
 * else touches PDO.
 */
final class Connection
{
    private ?\PDO $pdo = null;
    private int $depth = 0;
    private ?string $lockScope = null;

    public function __construct(
        private readonly string $dsn,
        private readonly string $user,
        private readonly string $password,
        private readonly Clock $clock,
        private readonly int $connectTimeoutSeconds = 5,
    ) {
    }

    public static function dsn(string $host, int $port, string $database): string
    {
        return "mysql:host={$host};port={$port};dbname={$database};charset=utf8mb4";
    }

    public function pdo(): \PDO
    {
        if ($this->pdo === null) {
            $pdo = new \PDO($this->dsn, $this->user, $this->password, [
                \PDO::ATTR_ERRMODE => \PDO::ERRMODE_EXCEPTION,
                \PDO::ATTR_DEFAULT_FETCH_MODE => \PDO::FETCH_ASSOC,
                \PDO::ATTR_EMULATE_PREPARES => false,
                \PDO::ATTR_STRINGIFY_FETCHES => false,
                \PDO::ATTR_TIMEOUT => $this->connectTimeoutSeconds,
                \Pdo\Mysql::ATTR_FOUND_ROWS => true,
            ]);
            $pdo->exec("SET time_zone = '+00:00', sql_mode = 'STRICT_ALL_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION'");
            $this->pdo = $pdo;
        }
        return $this->pdo;
    }

    public function disconnect(): void
    {
        $this->pdo = null;
        $this->depth = 0;
        $this->lockScope = null;
    }

    /** @param array<int|string, mixed> $params */
    public function execute(string $sql, array $params = []): int
    {
        return $this->run($sql, $params)->rowCount();
    }

    /**
     * @param array<int|string, mixed> $params
     * @return list<array<string, mixed>>
     */
    public function rows(string $sql, array $params = []): array
    {
        /** @var list<array<string, mixed>> $rows */
        $rows = $this->run($sql, $params)->fetchAll();
        return $rows;
    }

    /**
     * @param array<int|string, mixed> $params
     * @return array<string, mixed>|null
     */
    public function row(string $sql, array $params = []): ?array
    {
        $row = $this->run($sql, $params)->fetch();
        return is_array($row) ? $row : null;
    }

    /** @param array<int|string, mixed> $params */
    public function value(string $sql, array $params = []): mixed
    {
        $value = $this->run($sql, $params)->fetchColumn();
        return $value === false ? null : $value;
    }

    /**
     * @param array<int|string, mixed> $params
     * @return list<mixed>
     */
    public function column(string $sql, array $params = []): array
    {
        /** @var list<mixed> $values */
        $values = $this->run($sql, $params)->fetchAll(\PDO::FETCH_COLUMN, 0);
        return $values;
    }

    /** @param array<string, mixed> $row */
    public function insert(string $table, array $row): int
    {
        $columns = array_keys($row);
        $sql = sprintf(
            'INSERT INTO `%s` (%s) VALUES (%s)',
            $table,
            implode(', ', array_map(static fn (string $c): string => "`$c`", $columns)),
            implode(', ', array_fill(0, count($columns), '?')),
        );
        $this->run($sql, array_values($row));
        return (int) $this->pdo()->lastInsertId();
    }

    /**
     * @param array<string, mixed> $set
     * @param array<string, mixed> $where
     */
    public function update(string $table, array $set, array $where): int
    {
        $assignments = [];
        $params = [];
        foreach ($set as $column => $value) {
            $assignments[] = "`$column` = ?";
            $params[] = $value;
        }
        $conditions = [];
        foreach ($where as $column => $value) {
            if ($value === null) {
                $conditions[] = "`$column` IS NULL";
            } else {
                $conditions[] = "`$column` = ?";
                $params[] = $value;
            }
        }
        $sql = sprintf('UPDATE `%s` SET %s WHERE %s', $table, implode(', ', $assignments), implode(' AND ', $conditions));
        return $this->execute($sql, $params);
    }

    /**
     * @template T
     * @param callable(Connection): T $fn
     * @return T
     */
    public function transaction(callable $fn): mixed
    {
        $pdo = $this->pdo();
        if ($this->depth === 0) {
            $pdo->beginTransaction();
        } else {
            $pdo->exec('SAVEPOINT sp' . $this->depth);
        }
        $this->depth++;
        try {
            $result = $fn($this);
            $this->depth--;
            if ($this->depth === 0) {
                $pdo->commit();
            } else {
                $pdo->exec('RELEASE SAVEPOINT sp' . $this->depth);
            }
            return $result;
        } catch (\Throwable $e) {
            $this->depth--;
            if ($this->depth === 0) {
                if ($pdo->inTransaction()) {
                    $pdo->rollBack();
                }
            } else {
                $pdo->exec('ROLLBACK TO SAVEPOINT sp' . $this->depth);
            }
            throw $e;
        }
    }

    /** Whether a transaction(...) of this connection is running. */
    public function inTransaction(): bool
    {
        return $this->depth > 0;
    }

    public function now(): string
    {
        return $this->clock->now()->format('Y-m-d H:i:s.v');
    }

    public function format(\DateTimeInterface $dt): string
    {
        return \DateTimeImmutable::createFromInterface($dt)->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d H:i:s.v');
    }

    public function tableExists(string $table): bool
    {
        return (int) $this->value('SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?', [$table]) === 1;
    }

    /**
     * Take a named advisory lock; false when it could not be obtained in time. MariaDB lock names are
     * server-wide, so the name is scoped to the current database: two installations (or test
     * databases) on one server must not wait for each other's migrations or scheduler.
     */
    public function lock(string $name, int $timeoutSeconds): bool
    {
        return (int) $this->value('SELECT GET_LOCK(?, ?)', [$this->lockName($name), $timeoutSeconds]) === 1;
    }

    public function unlock(string $name): void
    {
        $this->value('SELECT RELEASE_LOCK(?)', [$this->lockName($name)]);
    }

    private function lockName(string $name): string
    {
        $this->lockScope ??= (string) $this->value('SELECT DATABASE()');
        $full = $this->lockScope . ':' . $name;
        // Lock names are limited to 64 characters.
        return strlen($full) <= 64 ? $full : substr(hash('sha256', $full), 0, 64);
    }

    /** @param array<int|string, mixed> $params */
    private function run(string $sql, array $params): \PDOStatement
    {
        $stmt = $this->pdo()->prepare($sql);
        $i = 1;
        foreach ($params as $key => $value) {
            $name = is_int($key) ? $i++ : (str_starts_with((string) $key, ':') ? $key : ':' . $key);
            $type = match (true) {
                is_int($value), is_bool($value) => \PDO::PARAM_INT,
                $value === null => \PDO::PARAM_NULL,
                default => \PDO::PARAM_STR,
            };
            $stmt->bindValue($name, is_bool($value) ? (int) $value : $value, $type);
        }
        $stmt->execute();
        return $stmt;
    }
}
