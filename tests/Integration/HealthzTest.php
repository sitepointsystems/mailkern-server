<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Http\HttpKernel;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\InternalApi;
use Mailkern\Tests\Support\IntegrationTestCase;

/**
 * GET /healthz: the status for anyone, the checks behind it on the internal port only (work item #709; a signed-in
 * operator also gets them, which Contract\HealthzAccessTest covers).
 */
final class HealthzTest extends IntegrationTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';

    /** @param array<string, string> $config */
    private function services(array $config = []): Services
    {
        return new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN] + $config), $this->clock);
    }

    /** @return array{0: Response, 1: array<string, mixed>} */
    private function health(Services $services, ?int $port = InternalApi::DEFAULT_PORT, string $id = 'test-request'): array
    {
        $response = $services->httpKernel()->handle(new Request('GET', '/healthz', $id, [], [], '', [], [], '172.18.0.5', $port));
        return [$response, json_decode($response->body, true, 8, JSON_THROW_ON_ERROR)];
    }

    public function testTheInternalPortAnswers200WithTheChecksWhenTheDatabaseAndRedisAreUp(): void
    {
        [$response, $body] = $this->health($this->services(), id: 'test-request-1');
        self::assertSame(200, $response->status, $response->body);
        self::assertSame('ok', $body['status']);
        self::assertTrue($body['checks']['database']['ok']);
        self::assertSame(basename((string) max(glob(dirname(__DIR__, 2) . '/database/migrations/*.sql') ?: ['']), '.sql'), $body['checks']['database']['schema_version']);
        self::assertSame([], $body['checks']['database']['pending_migrations']);
        self::assertTrue($body['checks']['redis']['ok']);
        self::assertSame('no-store', $response->headers['Cache-Control']);
        self::assertSame('test-request-1', $response->headers['X-Request-Id']);
    }

    public function testThePublicAnswerIsTheStatusAlone(): void
    {
        [$response, $body] = $this->health($this->services(), 8080);
        self::assertSame(200, $response->status, $response->body);
        self::assertSame(['status' => 'ok'], $body, 'no schema version, migrations or timings for anyone outside');

        [$down, $downBody] = $this->health($this->services(['REDIS_PORT' => '1', 'REDIS_HOST' => '127.0.0.1']), null);
        self::assertSame(503, $down->status);
        self::assertSame(['status' => 'unavailable'], $downBody, 'not even which dependency failed');
    }

    public function testHealthzAnswers503WhenTheDatabaseIsDown(): void
    {
        [$response, $body] = $this->health($this->services(['DB_PORT' => '1', 'DB_HOST' => '127.0.0.1']), id: 'test-request-2');
        self::assertSame(503, $response->status);
        self::assertSame('unavailable', $body['status']);
        self::assertFalse($body['checks']['database']['ok']);
        self::assertStringStartsWith('PDOException', $body['checks']['database']['error']);
        self::assertTrue($body['checks']['redis']['ok']);
    }

    public function testHealthzAnswers503WhenRedisIsDown(): void
    {
        [$response, $body] = $this->health($this->services(['REDIS_PORT' => '1', 'REDIS_HOST' => '127.0.0.1']), id: 'test-request-3');
        self::assertSame(503, $response->status);
        self::assertTrue($body['checks']['database']['ok']);
        self::assertFalse($body['checks']['redis']['ok']);
    }

    public function testHealthzAnswers503WhileAMigrationIsPending(): void
    {
        $root = sys_get_temp_dir() . '/mailkern-root-' . bin2hex(random_bytes(4));
        mkdir($root . '/database/migrations', 0777, true);
        foreach (glob(dirname(__DIR__, 2) . '/database/migrations/*.sql') ?: [] as $file) {
            copy($file, $root . '/database/migrations/' . basename($file));
        }
        file_put_contents($root . '/database/migrations/0999_not_applied.sql', 'CREATE TABLE never_applied (id INT PRIMARY KEY);');
        try {
            $services = new Services($this->configWith([]), $this->clock, $root);
            // the internal port's handler from the real root (the copy holds the migrations only)
            $response = (new HttpKernel($services->healthCheck(), $services->logger(), internal: $this->services()->internalApi()))
                ->handle(new Request('GET', '/healthz', 'test-request-4', port: InternalApi::DEFAULT_PORT));
            $body = json_decode($response->body, true, 8, JSON_THROW_ON_ERROR);
            self::assertSame(503, $response->status);
            self::assertSame(['0999_not_applied'], $body['checks']['database']['pending_migrations']);
        } finally {
            foreach (glob($root . '/database/migrations/*.sql') ?: [] as $file) {
                unlink($file);
            }
            rmdir($root . '/database/migrations');
            rmdir($root . '/database');
            rmdir($root);
        }
    }

    public function testTheHealthBodyNeverCarriesCredentialsOrHosts(): void
    {
        [$response] = $this->health($this->services(['DB_PASSWORD' => 'wrong-password-value', 'REDIS_PASSWORD' => 'wrong-redis-value']), id: 'test-request-5');
        self::assertSame(503, $response->status);
        self::assertStringNotContainsString('wrong-password-value', $response->body);
        self::assertStringNotContainsString('wrong-redis-value', $response->body);
        self::assertStringNotContainsString((string) getenv('DB_HOST'), $response->body);
    }

    public function testOtherPathsAreProblemResponsesWithTheRequestId(): void
    {
        $response = $this->services->httpKernel()->handle(new Request('GET', '/nothing-here', 'test-request-6'));
        self::assertSame(404, $response->status);
        self::assertSame('application/problem+json', $response->headers['Content-Type']);
        self::assertSame('test-request-6', $response->headers['X-Request-Id']);
    }
}
