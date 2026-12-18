<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\MailServer\ClientSetup\ClientServers;
use Mailkern\MailServer\ClientSetup\ClientSetup;
use PHPUnit\Framework\TestCase;

/**
 * The discovery contract for Mailkern's own client (work item #515, step 3; openapi/client-discovery.yaml): a design
 * only, nothing serves it yet. This keeps the document readable, its example valid against its own schema, and its
 * servers the same as the autoconfig answer's, so the day it is built it cannot disagree with the open standards.
 */
final class ClientDiscoveryContractTest extends TestCase
{
    private static function spec(): OpenApi
    {
        return new OpenApi(dirname(__DIR__, 2) . '/openapi/client-discovery.yaml');
    }

    public function testTheExampleMatchesTheSchema(): void
    {
        $op = self::spec()->operation('clientDiscovery');
        self::assertSame(['GET', '/.well-known/mailkern/discovery', 'public'], [$op->method, $op->path, $op->access]);
        self::assertSame(['200', '400', '404'], array_map('strval', array_keys($op->responses)));
        $example = self::spec()->document()['paths']['/.well-known/mailkern/discovery']['get']['responses']['200']['content']['application/json']['example'];
        $data = json_decode((string) json_encode($example, JSON_THROW_ON_ERROR), false, 64, JSON_THROW_ON_ERROR);
        self::assertSame([], (new SchemaValidator())->errors($data, $op->responses['200'] ?? []));
    }

    public function testASecretHasNoPlaceInTheAnswer(): void
    {
        $schema = (string) json_encode(self::spec()->operation('clientDiscovery')->responses['200']);
        self::assertDoesNotMatchRegularExpression('/"(password|token|secret|key)"\s*:/i', $schema);
    }

    public function testTheExampleNamesTheServersAutoconfigNames(): void
    {
        $example = self::spec()->document()['paths']['/.well-known/mailkern/discovery']['get']['responses']['200']['content']['application/json']['example'];
        $servers = new ClientServers((string) $example['servers']['imap']['host']);
        $config = simplexml_load_string(ClientSetup::autoconfig((string) $example['domain'], $servers));
        self::assertNotFalse($config);
        self::assertSame(
            [(string) $config->emailProvider->incomingServer->port, (string) $config->emailProvider->outgoingServer->hostname, (string) $config->emailProvider->outgoingServer->port],
            [(string) $example['servers']['imap']['port'], (string) $example['servers']['smtp']['host'], (string) $example['servers']['smtp']['port']],
        );
    }
}
