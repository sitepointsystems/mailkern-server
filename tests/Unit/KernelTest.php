<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Db\Connection;
use Mailkern\Db\Migrator;
use Mailkern\Kernel\Config;
use Mailkern\Kernel\ConfigException;
use Mailkern\Kernel\FrozenClock;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Logger;
use Mailkern\Kernel\Services;
use PHPUnit\Framework\TestCase;

final class KernelTest extends TestCase
{
    public function testMissingRequiredSettingsAreNamedTogether(): void
    {
        $config = Config::fromArray(['DB_HOST' => 'db', 'DB_NAME' => '  ']);
        try {
            $config->requireAll(['DB_HOST', 'DB_NAME', 'DB_PASSWORD']);
            self::fail('Expected a ConfigException.');
        } catch (ConfigException $e) {
            self::assertSame('Missing required setting(s): DB_NAME, DB_PASSWORD. Set them in the environment and start again.', $e->getMessage());
        }
    }

    public function testTheFeedbackAddressIsAnHttpsBaseOrNothing(): void
    {
        self::assertSame('https://mail.example.com', Services::httpsBase('mail.example.com'));
        self::assertSame('https://mail.example.com', Services::httpsBase(' https://Mail.Example.com/ '));
        self::assertSame('https://mail.example.com', Services::httpsBase('https://mail.example.com:443/some/path?x=1'));
        self::assertSame('https://mail.example.com:8443', Services::httpsBase('https://mail.example.com:8443'));
        self::assertSame('https://a.example.com', Services::httpsBase('https://a.example.com,https://b.example.com'), 'the first of a list');
        foreach (['', '   ', 'http://mail.example.com', 'https://user:pass@mail.example.com', 'https://', 'ftp://mail.example.com', 'https://mail_example!.com'] as $refused) {
            self::assertNull(Services::httpsBase($refused), $refused);
        }
    }

    public function testNumbersAreCheckedAndDefaultsApply(): void
    {
        $config = Config::fromArray(['A' => '12', 'B' => 'twelve']);
        self::assertSame(12, $config->int('A', 1));
        self::assertSame(7, $config->int('MISSING', 7));
        self::assertSame('fallback', $config->string('MISSING', 'fallback'));
        $this->expectException(ConfigException::class);
        $config->int('B', 1);
    }

    public function testIdsCarryTheirPrefixAreUniqueAndSortByTime(): void
    {
        $early = Ids::make(Ids::JOB, new \DateTimeImmutable('2026-01-01 00:00:00.000'));
        $late = Ids::make(Ids::JOB, new \DateTimeImmutable('2026-01-01 00:00:00.001'));
        self::assertTrue(Ids::valid($early, 'job'));
        self::assertFalse(Ids::valid($early, 'msg'));
        self::assertLessThan(0, strcmp($early, $late));
        $many = [];
        for ($i = 0; $i < 500; $i++) {
            $many[Ids::make('job')] = true;
        }
        self::assertCount(500, $many);
        $this->expectException(\InvalidArgumentException::class);
        Ids::make('Bad Prefix');
    }

    public function testTheLoggerWritesJsonLinesAndDropsLowerLevels(): void
    {
        $stream = fopen('php://memory', 'w+b');
        self::assertIsResource($stream);
        $logger = new Logger('warning', $stream);
        $logger->info('hidden');
        $logger->error('shown', ['exception' => new \RuntimeException('boom'), 'id' => 3]);
        rewind($stream);
        $lines = array_values(array_filter(explode("\n", (string) stream_get_contents($stream))));
        self::assertCount(1, $lines);
        $line = json_decode($lines[0], true, 8, JSON_THROW_ON_ERROR);
        self::assertSame('error', $line['level']);
        self::assertSame('shown', $line['message']);
        self::assertSame(3, $line['id']);
        self::assertSame(['class' => 'RuntimeException', 'message' => 'boom'], array_intersect_key($line['exception'], ['class' => 1, 'message' => 1]));
    }

    public function testMigrationFilesSplitIntoStatementsOutsideQuotesAndComments(): void
    {
        $migrator = new Migrator(new Connection('mysql:host=unused', 'u', 'p', new FrozenClock()), '/nonexistent');
        $sql = "-- a comment; with a semicolon\nCREATE TABLE a (x VARCHAR(5) DEFAULT 'a;b');\nINSERT INTO a VALUES ('it''s; fine');\n\n";
        self::assertSame(["CREATE TABLE a (x VARCHAR(5) DEFAULT 'a;b')", "INSERT INTO a VALUES ('it''s; fine')"], $migrator->statements($sql));
    }

    public function testTheRealMigrationsStartWithTheSchemaVersionTable(): void
    {
        $migrator = new Migrator(new Connection('mysql:host=unused', 'u', 'p', new FrozenClock()), dirname(__DIR__, 2) . '/database/migrations');
        $files = $migrator->files();
        self::assertSame('0001_schema_migrations', array_key_first($files));
        self::assertStringContainsString('CREATE TABLE IF NOT EXISTS schema_migrations', (string) file_get_contents($files['0001_schema_migrations']));
    }
}
