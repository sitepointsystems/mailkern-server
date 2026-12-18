<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Db\Connection;
use Mailkern\Db\Migrator;
use Mailkern\Kernel\FrozenClock;
use PHPUnit\Framework\TestCase;

/** The migration runner against a database of its own, created and dropped by each test. */
final class MigratorTest extends TestCase
{
    private const string DATABASE = 'mailkern_migrator_test';

    private \PDO $server;
    private Connection $db;
    private string $dir;

    protected function setUp(): void
    {
        $this->server = new \PDO('mysql:host=' . getenv('DB_HOST') . ';port=' . (getenv('DB_PORT') ?: '3306'), (string) getenv('DB_USER'), (string) getenv('DB_PASSWORD'), [\PDO::ATTR_ERRMODE => \PDO::ERRMODE_EXCEPTION]);
        $this->server->exec('DROP DATABASE IF EXISTS ' . self::DATABASE);
        $this->server->exec('CREATE DATABASE ' . self::DATABASE);
        $this->db = new Connection(Connection::dsn((string) getenv('DB_HOST'), (int) (getenv('DB_PORT') ?: 3306), self::DATABASE), (string) getenv('DB_USER'), (string) getenv('DB_PASSWORD'), new FrozenClock());
        $this->dir = sys_get_temp_dir() . '/mailkern-migrations-' . bin2hex(random_bytes(4));
        mkdir($this->dir);
        foreach (glob(dirname(__DIR__, 2) . '/database/migrations/*.sql') ?: [] as $file) {
            copy($file, $this->dir . '/' . basename($file));
        }
    }

    protected function tearDown(): void
    {
        $this->db->disconnect();
        $this->server->exec('DROP DATABASE IF EXISTS ' . self::DATABASE);
        foreach (glob($this->dir . '/*.sql') ?: [] as $file) {
            unlink($file);
        }
        rmdir($this->dir);
    }

    public function testTheFirstMigrationCreatesTheSchemaVersionTableAndIsRecordedInIt(): void
    {
        $migrator = new Migrator($this->db, $this->dir);
        self::assertFalse($this->db->tableExists('schema_migrations'));
        $all = array_map(static fn (string $f): string => basename($f, '.sql'), glob($this->dir . '/*.sql') ?: []);
        sort($all);
        self::assertSame('0001_schema_migrations', $all[0]);
        self::assertSame($all, $migrator->migrate());
        self::assertTrue($this->db->tableExists('schema_migrations'));
        self::assertSame($all, array_map('strval', $this->db->column('SELECT name FROM schema_migrations ORDER BY name')));
        self::assertSame([], $migrator->pending());
    }

    public function testRunningTheMigrationsTwiceAppliesNothingAndKeepsTheData(): void
    {
        $migrator = new Migrator($this->db, $this->dir);
        $migrator->migrate();
        $this->db->execute("INSERT INTO scheduler_runs (task, status, started_at) VALUES ('kept', 'ok', '2026-12-03 12:00:00')");
        $before = $this->db->rows('SELECT name, checksum, applied_at FROM schema_migrations ORDER BY name');

        self::assertSame([], $migrator->migrate());
        self::assertSame([], (new Migrator($this->db, $this->dir))->migrate());

        self::assertSame($before, $this->db->rows('SELECT name, checksum, applied_at FROM schema_migrations ORDER BY name'));
        self::assertSame('kept', $this->db->value('SELECT task FROM scheduler_runs'));
    }

    /** #1095: 0044 only adds, its rollback leaves the schema as it was before, and it applies again after that. */
    public function testTheImportSettingsMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0044_tenant_import_settings');
    }

    /** #1425: 0047 only adds the domain icon setting, and its rollback takes it away again. */
    public function testTheDomainIconsMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0047_tenant_domain_icons');
    }

    /** #1480: 0050 only adds the domain icons' source, request cap and request count, and its rollback takes them away. */
    public function testTheDomainIconSourceMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0050_tenant_domain_icons_source');
    }

    /** #1098: so does 0045, and a policy from before it has the defaults. */
    public function testTheVirusPolicyMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0045_virus_policy');
        $defaults = $this->db->rows("SELECT column_name AS name, column_default AS value FROM information_schema.columns WHERE table_schema = ? AND table_name = 'mail_spam_policies' AND column_name LIKE 'virus%' ORDER BY ordinal_position", [self::DATABASE]);
        self::assertSame(\Mailkern\MailServer\SpamPolicy::VIRUS_DEFAULTS, array_map(static fn (mixed $v): string => trim((string) $v, "'"), array_column($defaults, 'value', 'name')));
    }

    /** #1418 S1: so does 0046, and an account from before it has its calendar off. */
    public function testTheLinkedAccountCalendarMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0046_linked_account_calendar');
        $default = $this->db->value("SELECT column_default FROM information_schema.columns WHERE table_schema = ? AND table_name = 'linked_accounts' AND column_name = 'calendar_enabled'", [self::DATABASE]);
        self::assertSame('0', trim((string) $default, "'"));
    }

    /** #1117: so does 0048, and an import from before it reads the main mailbox alone, with no archive count. */
    public function testTheImportArchiveMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0048_mailbox_import_archive');
        $defaults = $this->db->rows("SELECT column_name AS name, column_default AS value FROM information_schema.columns WHERE table_schema = ? AND table_name = 'mailbox_imports' AND column_name IN ('include_archive', 'archive_messages_imported') ORDER BY column_name", [self::DATABASE]);
        self::assertSame(['archive_messages_imported' => '0', 'include_archive' => '0'], array_map(static fn (mixed $v): string => trim((string) $v, "'"), array_column($defaults, 'value', 'name')));
    }

    /** #969: so does 0049, and a hold from before it has no level (it counts as placed by the tenant itself). */
    public function testTheHoldLevelMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0049_litigation_hold_level');
        $nullable = $this->db->rows("SELECT table_name AS t, is_nullable AS n FROM information_schema.columns WHERE table_schema = ? AND column_name IN ('hold_by_level', 'mail_hold_by_level') ORDER BY table_name", [self::DATABASE]);
        self::assertSame([['t' => 'mailboxes', 'n' => 'YES'], ['t' => 'tenants', 'n' => 'YES']], array_map(static fn (array $r): array => ['t' => (string) $r['t'], 'n' => (string) $r['n']], $nullable));
    }

    private function assertAddsAndRollsBack(string $name): void
    {
        $file = "$this->dir/$name.sql";
        $sql = (string) file_get_contents($file);
        foreach (glob($this->dir . '/*.sql') ?: [] as $later) {
            if (basename($later) >= "$name.sql") {
                unlink($later);
            }
        }
        $migrator = new Migrator($this->db, $this->dir);
        $migrator->migrate();
        $schema = fn (): array => $this->db->rows('SELECT table_name, column_name, ordinal_position, column_type, is_nullable FROM information_schema.columns WHERE table_schema = ? ORDER BY table_name, ordinal_position', [self::DATABASE]);
        $before = $schema();

        file_put_contents($file, $sql);
        self::assertSame([$name], $migrator->migrate());
        $after = $schema();
        self::assertNotSame($before, $after);

        $rollback = (string) preg_replace('/^--.*$/m', '', (string) file_get_contents(dirname(__DIR__, 2) . "/database/rollbacks/$name.sql"));
        foreach (array_filter(array_map('trim', explode(';', $rollback))) as $statement) {
            $this->db->execute($statement);
        }
        self::assertSame($before, $schema());
        self::assertSame([$name], $migrator->migrate());
        self::assertSame($after, $schema());
    }

    public function testANewMigrationIsAppliedOnTheNextRunOnly(): void
    {
        $migrator = new Migrator($this->db, $this->dir);
        $migrator->migrate();
        file_put_contents($this->dir . '/0003_example.sql', "CREATE TABLE example_rows (id INT PRIMARY KEY);\nINSERT INTO example_rows VALUES (1);\n");
        self::assertSame(['0003_example'], $migrator->pending());
        self::assertSame(['0003_example'], $migrator->migrate());
        self::assertSame([], $migrator->migrate());
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM example_rows'));
    }

    public function testAMigrationChangedAfterItWasAppliedIsRefused(): void
    {
        $migrator = new Migrator($this->db, $this->dir);
        $migrator->migrate();
        file_put_contents($this->dir . '/0002_jobs.sql', "\n-- edited", FILE_APPEND);
        $this->expectExceptionMessage('Migration 0002_jobs changed after it was applied. Add a new migration instead.');
        $migrator->migrate();
    }

    public function testAMigrationSetThatNeverCreatesTheVersionTableIsRefused(): void
    {
        $dir = $this->dir . '-bad';
        mkdir($dir);
        file_put_contents($dir . '/0001_other.sql', 'CREATE TABLE other_table (id INT PRIMARY KEY);');
        try {
            (new Migrator($this->db, $dir))->migrate();
            self::fail('Expected the migrator to refuse.');
        } catch (\RuntimeException $e) {
            self::assertStringContainsString('the first migration must create it', $e->getMessage());
        } finally {
            unlink($dir . '/0001_other.sql');
            rmdir($dir);
        }
    }
}
