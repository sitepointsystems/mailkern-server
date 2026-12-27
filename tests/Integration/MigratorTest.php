<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Db\Connection;
use Mailkern\Db\Migrator;
use Mailkern\Kernel\FrozenClock;
use Mailkern\MailServer\MailboxSettingsRules;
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

    /** #1465: 0052 only adds the AI assist setting, its rollback takes it away, and the cap and privacy defaults hold. */
    public function testTheTenantAiSettingsMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0052_tenant_ai_settings');
        $defaults = $this->db->rows("SELECT column_name AS name, column_default AS value FROM information_schema.columns WHERE table_schema = ? AND table_name = 'tenant_ai_settings' AND column_name IN ('cap_micro_usd', 'zero_retention', 'region') ORDER BY column_name", [self::DATABASE]);
        self::assertSame(['cap_micro_usd' => '10000000', 'region' => 'global', 'zero_retention' => '1'], array_map(static fn (mixed $v): string => trim((string) $v, "'"), array_column($defaults, 'value', 'name')));
    }

    /** #1552: 0064 drops the set-password links' table, and its rollback makes the same table again. */
    public function testTheDropPasswordTokensMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0064_drop_password_tokens');
        self::assertNull($this->db->value('SELECT 1 FROM information_schema.tables WHERE table_schema = ? AND table_name = ?', [self::DATABASE, 'password_tokens']));
    }

    /** #1465: 0053 only adds the monthly AI assist spend, and its rollback takes it away. */
    public function testTheTenantAiUsageMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0053_tenant_ai_usage');
    }

    /** #1467: 0054 only adds a mailbox user's own AI assist setting, its rollback takes it away, and AI is on by default. */
    public function testTheMailboxAiSettingsMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0054_mailbox_ai_settings');
        $default = $this->db->value("SELECT column_default FROM information_schema.columns WHERE table_schema = ? AND table_name = 'mailbox_ai_settings' AND column_name = 'enabled'", [self::DATABASE]);
        self::assertSame('1', trim((string) $default, "'"));
    }

    /** #872: 0055 only adds the recipient domain hash and its index on tenant and hash, and its rollback takes them away. */
    public function testTheMessageDomainHashMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0055_message_to_domain_hash');
        $index = $this->db->rows("SELECT column_name AS c FROM information_schema.statistics WHERE table_schema = ? AND table_name = 'messages' AND index_name = 'ix_messages_to_domain' ORDER BY seq_in_index", [self::DATABASE]);
        self::assertSame(['tenant_id', 'to_domain_hash'], array_map(static fn (array $r): string => (string) $r['c'], $index));
        $nullable = $this->db->value("SELECT is_nullable FROM information_schema.columns WHERE table_schema = ? AND table_name = 'messages' AND column_name = 'to_domain_hash'", [self::DATABASE]);
        self::assertSame('YES', $nullable, 'a row from before 0055 has no domain hash until the backfill');
    }

    /** #785: 0056 only adds where a connection's feedback is subscribed, empty for a connection from before it, and its rollback takes it away. */
    public function testTheSesFeedbackEndpointMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0056_ses_feedback_endpoint');
        $nullable = $this->db->value("SELECT is_nullable FROM information_schema.columns WHERE table_schema = ? AND table_name = 'ses_connections' AND column_name = 'feedback_endpoint'", [self::DATABASE]);
        self::assertSame('YES', $nullable, 'not known for a connection subscribed before 0056');
    }

    /** #1492: 0057 only adds a tenant's never look up list, empty for a setting from before it, and its rollback takes it away. */
    public function testTheDomainIconsNeverLookUpMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0057_tenant_domain_icons_never_look_up');
        $nullable = $this->db->value("SELECT is_nullable FROM information_schema.columns WHERE table_schema = ? AND table_name = 'tenant_domain_icons' AND column_name = 'never_look_up'", [self::DATABASE]);
        self::assertSame('YES', $nullable, 'no list for a setting saved before 0057');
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

    /** #1147 S4: so does 0060, and an import from before it brings the mail alone (NULL), with no other kind's counts. */
    public function testTheImportBringsMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0060_mailbox_import_brings');
        $columns = $this->db->rows("SELECT column_name AS name, is_nullable AS n, column_default AS d FROM information_schema.columns WHERE table_schema = ? AND table_name = 'mailbox_imports' AND column_name IN ('brings', 'kind_counts') ORDER BY column_name", [self::DATABASE]);
        self::assertSame([['brings', 'YES'], ['kind_counts', 'YES']], array_map(static fn (array $r): array => [(string) $r['name'], (string) $r['n']], $columns));
        foreach ($columns as $c) {
            self::assertContains($c['d'], [null, 'NULL'], (string) $c['name']);
        }
    }

    /** #969: so does 0049, and a hold from before it has no level (it counts as placed by the tenant itself). */
    public function testTheHoldLevelMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0049_litigation_hold_level');
        $nullable = $this->db->rows("SELECT table_name AS t, is_nullable AS n FROM information_schema.columns WHERE table_schema = ? AND column_name IN ('hold_by_level', 'mail_hold_by_level') ORDER BY table_name", [self::DATABASE]);
        self::assertSame([['t' => 'mailboxes', 'n' => 'YES'], ['t' => 'tenants', 'n' => 'YES']], array_map(static fn (array $r): array => ['t' => (string) $r['t'], 'n' => (string) $r['n']], $nullable));
    }

    /** #1550: 0065 adds the default quota columns and widens the notice kinds, and its rollback undoes both. */
    public function testTheTenantMailDefaultsMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0065_tenant_mail_defaults');
        $kind = (string) $this->db->value("SELECT column_type FROM information_schema.columns WHERE table_schema = ? AND table_name = 'notices' AND column_name = 'kind'", [self::DATABASE]);
        self::assertSame("enum('webhook_endpoint_disabled','mail_storage_high','mail_storage_full')", $kind);
    }

    /** #1648: 0066 adds the session kind, the platform and the device name, every old row a browser session; its rollback undoes it. */
    public function testTheDeviceSessionsMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0066_mailbox_device_sessions');
        $kind = (string) $this->db->value("SELECT column_type FROM information_schema.columns WHERE table_schema = ? AND table_name = 'mailbox_web_sessions' AND column_name = 'kind'", [self::DATABASE]);
        self::assertSame("enum('browser','device')", $kind);
        $default = (string) $this->db->value("SELECT column_default FROM information_schema.columns WHERE table_schema = ? AND table_name = 'mailbox_web_sessions' AND column_name = 'kind'", [self::DATABASE]);
        self::assertSame("'browser'", $default);
    }

    /**
     * #1704: 0067 adds the catch-all, off for every domain, and its rollback undoes it. Then up, down and up again with
     * a domain, its mailbox and a catch-all in the tables: the rows stay, only the setting goes.
     */
    public function testTheCatchAllMigrationAndItsRollback(): void
    {
        $name = '0067_mail_domain_catch_all';
        $this->assertAddsAndRollsBack($name);

        $by = "NOW(3), 'system', 'system', NOW(3)";
        $this->db->execute("INSERT INTO tenants (id, public_id, name, created_at, created_by_type, created_by_label, updated_at) VALUES (1, 'tnt_1', 'Acme', $by)");
        $this->db->execute("INSERT INTO mail_domains (id, public_id, tenant_id, domain, created_at, created_by_type, created_by_label, updated_at) VALUES (1, 'mdm_1', 1, 'example.com', $by)");
        foreach ([1 => 'one', 2 => 'two'] as $id => $local) {
            $this->db->execute("INSERT INTO mailboxes (id, public_id, tenant_id, mail_domain_id, local_part, address, store_id, password_hash, password_changed_at, created_at, created_by_type, created_by_label, updated_at)"
                . " VALUES ($id, 'mbx_$id', 1, 1, '$local', '$local@example.com', 'store-$id', 'x', NOW(3), $by)");
        }
        $catchAll = fn (): mixed => $this->db->value('SELECT catch_all_mailbox_id FROM mail_domains WHERE id = 1');
        self::assertNull($catchAll(), 'off for a domain that says nothing');
        $this->db->execute('UPDATE mail_domains SET catch_all_mailbox_id = 1 WHERE id = 1');
        $this->db->execute('DELETE FROM mailboxes WHERE id = 1');
        self::assertNull($catchAll(), 'erasing the mailbox turns it off');
        $this->db->execute('UPDATE mail_domains SET catch_all_mailbox_id = 2 WHERE id = 1');

        $this->rollBack($name);
        self::assertSame(['example.com', 'two@example.com'], [$this->db->value('SELECT domain FROM mail_domains'), $this->db->value('SELECT address FROM mailboxes')]);
        self::assertSame([$name], (new Migrator($this->db, $this->dir))->migrate());
        self::assertSame(['example.com', 'two@example.com'], [$this->db->value('SELECT domain FROM mail_domains'), $this->db->value('SELECT address FROM mailboxes')]);
        self::assertNull($catchAll());
    }

    /**
     * #1754: 0068 adds the forward address, none for every mailbox, and the empty list of allowed domains, and its rollback
     * undoes it. Then up, down and up again with a mailbox that forwards: the mailbox stays, only the setting goes.
     */
    public function testTheForwardMigrationAndItsRollback(): void
    {
        $name = '0068_mailbox_forward_to';
        $this->assertAddsAndRollsBack($name);

        $by = "NOW(3), 'system', 'system', NOW(3)";
        $this->db->execute("INSERT INTO tenants (id, public_id, name, created_at, created_by_type, created_by_label, updated_at) VALUES (1, 'tnt_1', 'Acme', $by)");
        $this->db->execute("INSERT INTO mail_domains (id, public_id, tenant_id, domain, created_at, created_by_type, created_by_label, updated_at) VALUES (1, 'mdm_1', 1, 'example.com', $by)");
        $this->db->execute("INSERT INTO mailboxes (id, public_id, tenant_id, mail_domain_id, local_part, address, store_id, password_hash, password_changed_at, created_at, created_by_type, created_by_label, updated_at)"
            . " VALUES (1, 'mbx_1', 1, 1, 'one', 'one@example.com', 'store-1', 'x', NOW(3), $by)");
        $forward = fn (): array => [$this->db->value('SELECT address FROM mailboxes'), $this->db->value('SELECT forward_to FROM mailboxes'), (int) $this->db->value('SELECT COUNT(*) FROM mail_forward_domains')];
        self::assertSame(['one@example.com', null, 0], $forward(), 'none for a mailbox that says nothing, and no domain allowed');
        $this->db->execute("UPDATE mailboxes SET forward_to = 'a@in.example.com'");
        $this->db->execute("INSERT INTO mail_forward_domains (public_id, domain, created_at, created_by_label) VALUES ('fwd_1', 'in.example.com', NOW(3), 'system')");
        self::assertSame(['one@example.com', 'a@in.example.com', 1], $forward());

        $this->rollBack($name);
        self::assertSame('one@example.com', $this->db->value('SELECT address FROM mailboxes'));
        self::assertSame([$name], (new Migrator($this->db, $this->dir))->migrate());
        self::assertSame(['one@example.com', null, 0], $forward());
    }

    /** #1855: 0070 adds the shared mailbox an import reads, NULL (the person's own) for one from before; its rollback undoes it. */
    public function testTheImportSourceMailboxMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0070_mailbox_import_source_mailbox');
        self::assertSame('YES', (string) $this->db->value("SELECT is_nullable FROM information_schema.columns WHERE table_schema = ? AND table_name = 'mailbox_imports' AND column_name = 'source_mailbox'", [self::DATABASE]));
    }

    /** #1880: 0071 adds the platform's AI setting (off, no shared cap), the tenant's switch (on) and the platform's part of the usage; its rollback undoes it. */
    public function testThePlatformAiSettingsMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0071_platform_ai_settings');
        $row = $this->db->row('SELECT * FROM platform_ai_settings WHERE id = 1');
        self::assertNotNull($row);
        self::assertSame([0, null, null, 10_000_000, 1, 0], [(int) $row['enabled'], $row['key_sealed'], $row['cap_micro_usd'], (int) $row['tenant_cap_micro_usd'], (int) $row['zero_retention'], (int) $row['version']]);
        $default = $this->db->value("SELECT column_default FROM information_schema.columns WHERE table_schema = ? AND table_name = 'tenant_ai_settings' AND column_name = 'enabled'", [self::DATABASE]);
        self::assertSame('1', trim((string) $default, "'"), 'on for every tenant');
    }

    /** #1779: 0072 adds the mark of an expiry notice, off for every message from before it; its rollback undoes it. */
    public function testTheExpiryNoticeMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0072_message_expiry_notice');
        $column = $this->db->row("SELECT is_nullable AS nullable, column_default AS initial FROM information_schema.columns WHERE table_schema = ? AND table_name = 'messages' AND column_name = 'expiry_notice'", [self::DATABASE]);
        self::assertSame(['nullable' => 'NO', 'initial' => '0'], array_map(static fn (mixed $v): string => trim((string) $v, "'"), $column ?? []));
    }

    /** #2235: 0074 only adds the mailboxes' settings documents, empty at first and at most 64 KB each; its rollback takes them away. */
    public function testTheMailboxSettingsMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0074_mailbox_settings');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_settings'));
        $limit = $this->db->value("SELECT character_octet_length FROM information_schema.columns WHERE table_schema = ? AND table_name = 'mailbox_settings' AND column_name = 'settings'", [self::DATABASE]);
        self::assertSame(MailboxSettingsRules::MAX_BYTES, (int) $limit);
    }

    /** #2240: 0073 adds the platform's limit of linked accounts a mailbox, none until it is set; its rollback undoes it. */
    public function testTheLinkedAccountsLimitMigrationAndItsRollback(): void
    {
        $this->assertAddsAndRollsBack('0073_platform_linked_accounts');
        $row = $this->db->row('SELECT max_per_mailbox, version FROM platform_linked_accounts WHERE id = 1');
        self::assertNotNull($row);
        self::assertSame([null, 0], [$row['max_per_mailbox'], (int) $row['version']]);
    }

    /**
     * #1774: 0069 signs out exactly the sessions the audit log says were converted. A device that signed in with the
     * password, a browser session and another mailbox's sessions stay. Its rollback brings nothing back.
     */
    public function testTheConvertedDeviceSessionsMigrationAndItsRollback(): void
    {
        $name = '0069_end_converted_device_sessions';
        $file = "$this->dir/$name.sql";
        $sql = (string) file_get_contents($file);
        foreach (glob($this->dir . '/*.sql') ?: [] as $later) {
            if (basename($later) >= "$name.sql") {
                unlink($later);
            }
        }
        $migrator = new Migrator($this->db, $this->dir);
        $migrator->migrate();

        $by = "NOW(3), 'system', 'system', NOW(3)";
        $this->db->execute("INSERT INTO tenants (id, public_id, name, created_at, created_by_type, created_by_label, updated_at) VALUES (1, 'tnt_1', 'Acme', $by)");
        $this->db->execute("INSERT INTO mail_domains (id, public_id, tenant_id, domain, created_at, created_by_type, created_by_label, updated_at) VALUES (1, 'mdm_1', 1, 'example.com', $by)");
        foreach ([1 => 'one', 2 => 'two'] as $id => $local) {
            $this->db->execute("INSERT INTO mailboxes (id, public_id, tenant_id, mail_domain_id, local_part, address, store_id, password_hash, password_changed_at, created_at, created_by_type, created_by_label, updated_at)"
                . " VALUES ($id, 'mbx_$id', 1, 1, '$local', '$local@example.com', 'store-$id', 'x', NOW(3), $by)");
        }
        $session = function (string $id, int $mailbox, string $kind): void {
            $this->db->execute("INSERT INTO mailbox_web_sessions (public_id, tenant_id, mailbox_id, token_hash, kind, platform, created_at, last_seen_at, expires_at) VALUES (?, 1, ?, ?, ?, ?, NOW(3), NOW(3), '9999-12-31 23:59:59.000')",
                [$id, $mailbox, hash('sha256', $id), $kind, $kind === 'device' ? 'ios' : null]);
        };
        $audit = function (string $action, string $session): void {
            $this->db->execute("INSERT INTO audit_events (public_id, tenant_id, actor_type, actor_label, action, target_type, target_public_id, detail, created_at) VALUES (?, 1, 'mailbox', 'one@example.com', ?, 'mailbox', 'mbx_1', ?, NOW(3))",
                ['aud_' . bin2hex(random_bytes(6)), $action, json_encode(['session' => $session, 'platform' => 'ios'], JSON_THROW_ON_ERROR)]);
        };
        $session('wss_converted', 1, 'device');
        $audit('mailbox.web_signed_in', 'wss_converted');
        $audit('mailbox.web_session_became_device', 'wss_converted');
        $audit('mailbox.web_session_became_device', 'wss_gone_already');
        $session('wss_password', 1, 'device');
        $audit('mailbox.web_signed_in', 'wss_password');
        $session('wss_browser', 1, 'browser');
        $audit('mailbox.web_signed_in', 'wss_browser');
        $session('wss_other_device', 2, 'device');
        $session('wss_other_browser', 2, 'browser');
        $left = fn (): array => array_map('strval', $this->db->column('SELECT public_id FROM mailbox_web_sessions ORDER BY id'));
        $stay = ['wss_password', 'wss_browser', 'wss_other_device', 'wss_other_browser'];

        file_put_contents($file, $sql);
        self::assertSame([$name], $migrator->migrate());
        self::assertSame($stay, $left());
        self::assertSame(2, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.web_session_became_device'"), 'the audit log stays');

        $this->rollBack($name);
        self::assertSame($stay, $left(), 'the rollback brings nothing back and removes nothing');
        self::assertSame([$name], $migrator->migrate());
        self::assertSame($stay, $left());
    }

    /** Run the rollback file as the mariadb client would. */
    private function rollBack(string $name): void
    {
        $rollback = (string) preg_replace('/^--.*$/m', '', (string) file_get_contents(dirname(__DIR__, 2) . "/database/rollbacks/$name.sql"));
        foreach (array_filter(array_map('trim', explode(';', $rollback))) as $statement) {
            $this->db->execute($statement);
        }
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

        $this->rollBack($name);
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
