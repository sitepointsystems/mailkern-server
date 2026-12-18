<?php

declare(strict_types=1);

namespace Mailkern\Db;

/**
 * Forward-only SQL migrations, copied from HeySender (Db/Migrator). Files in database/migrations are
 * applied in name order under a database advisory lock, each statement on its own, and recorded with
 * a checksum so a changed file is refused instead of silently re-run against a different schema.
 *
 * Unlike HeySender, the schema version table is not created here: it is the first migration
 * (0001_schema_migrations.sql). Until it exists, nothing counts as applied; once 0001 has run, it is
 * recorded in the table it created. Running the migrator again applies nothing and changes nothing.
 *
 * MariaDB cannot roll back DDL, so a file that fails half way leaves the statements before the failure
 * applied and the file unrecorded. Each migration therefore holds one change, written so that a re-run
 * after a fix is safe (CREATE TABLE IF NOT EXISTS where it matters).
 */
final class Migrator
{
    public const string TABLE = 'schema_migrations';
    private const string LOCK = 'mailkern_migrate';

    public function __construct(private readonly Connection $db, private readonly string $directory)
    {
    }

    /** @return list<string> names applied in this run */
    public function migrate(): array
    {
        if (!$this->db->lock(self::LOCK, 120)) {
            throw new \RuntimeException('Could not obtain the migration lock within 120 seconds.');
        }
        try {
            $applied = $this->applied();
            $ran = [];
            foreach ($this->files() as $name => $path) {
                $sql = (string) file_get_contents($path);
                $checksum = hash('sha256', $sql);
                if (isset($applied[$name])) {
                    if (!hash_equals($applied[$name], $checksum)) {
                        throw new \RuntimeException("Migration $name changed after it was applied. Add a new migration instead.");
                    }
                    continue;
                }
                foreach ($this->statements($sql) as $statement) {
                    $this->db->execute($statement);
                }
                if (!$this->db->tableExists(self::TABLE)) {
                    throw new \RuntimeException("Migration $name ran, but the " . self::TABLE . ' table does not exist: the first migration must create it.');
                }
                $this->db->insert(self::TABLE, ['name' => $name, 'checksum' => $checksum, 'applied_at' => $this->db->now()]);
                $ran[] = $name;
            }
            return $ran;
        } finally {
            $this->db->unlock(self::LOCK);
        }
    }

    /** @return array<string, string> name => checksum of every applied migration */
    public function applied(): array
    {
        if (!$this->db->tableExists(self::TABLE)) {
            return [];
        }
        $applied = [];
        foreach ($this->db->rows('SELECT name, checksum FROM ' . self::TABLE) as $row) {
            $applied[(string) $row['name']] = (string) $row['checksum'];
        }
        return $applied;
    }

    /** @return list<string> migration files not applied yet */
    public function pending(): array
    {
        return array_values(array_diff(array_keys($this->files()), array_keys($this->applied())));
    }

    /** @return array<string, string> name => path */
    public function files(): array
    {
        $paths = glob(rtrim($this->directory, '/') . '/*.sql') ?: [];
        sort($paths, SORT_STRING);
        $files = [];
        foreach ($paths as $path) {
            $files[basename($path, '.sql')] = $path;
        }
        return $files;
    }

    /**
     * Split a migration file into statements. Comments are stripped; a semicolon ends a statement only
     * outside quotes, so string literals containing semicolons survive.
     *
     * @return list<string>
     */
    public function statements(string $sql): array
    {
        $out = [];
        $buffer = '';
        $quote = null;
        $length = strlen($sql);
        for ($i = 0; $i < $length; $i++) {
            $ch = $sql[$i];
            if ($quote === null && $ch === '-' && ($sql[$i + 1] ?? '') === '-') {
                $end = strpos($sql, "\n", $i);
                $i = $end === false ? $length : $end;
                continue;
            }
            if ($quote === null && ($ch === "'" || $ch === '"' || $ch === '`')) {
                $quote = $ch;
            } elseif ($quote !== null && $ch === $quote) {
                if (($sql[$i + 1] ?? '') === $quote) {
                    $buffer .= $ch;
                    $i++;
                } else {
                    $quote = null;
                }
            } elseif ($quote === null && $ch === ';') {
                $statement = trim($buffer);
                if ($statement !== '') {
                    $out[] = $statement;
                }
                $buffer = '';
                continue;
            }
            $buffer .= $ch;
        }
        $statement = trim($buffer);
        if ($statement !== '') {
            $out[] = $statement;
        }
        return $out;
    }
}
