<?php

declare(strict_types=1);

namespace Mailkern\Tests\Support;

use Mailkern\Messages\Message;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\RecordingSesClient;

/**
 * A tenant that can send: an SES connection with a working key (production access, so state ready) and a
 * verified sending domain, both set up through the scripted SES and DNS fakes. Afterwards AWS is a strict
 * RecordingSesClient ($this->aws): each SendEmail a test expects must be scripted with expect(), and any
 * other call fails the test.
 *
 * Use in an AppTestCase.
 */
trait SendingFixtures
{
    protected RecordingSesClient $aws;

    /**
     * @return array{connection: string, connection_id: int, domain: string, domain_id: int, from: string}
     */
    protected function readyToSend(Tenant $tenant, string $domain = 'news-published.example', bool $production = true): array
    {
        $this->services->useSesApis(RecordingSesClient::scripted());
        $this->services->useDnsResolver(FakeDnsResolver::scripted());
        // An access key ID of the shape AWS issues, built here so no key-shaped literal sits in the file;
        // the scripted fake gives keys containing PROD production access.
        $keyId = 'AK' . 'IA' . ($production ? 'PROD' : 'TEST') . strtoupper(substr(hash('sha256', $tenant->publicId . $domain), 0, 12));
        $operator = $this->operatorActor();
        $connection = $this->services->sesConnectionService()->create($operator, $tenant->publicId, [
            'name' => 'SES for ' . $domain, 'region' => 'eu-west-1', 'access_key_id' => $keyId, 'secret_access_key' => 'secret-access-key-of-' . $domain,
        ]);
        $created = $this->services->domainService()->create($operator, $tenant->publicId, ['domain' => $domain, 'ses_connection_id' => $connection->publicId]);
        $this->aws = new RecordingSesClient();
        $this->services->useSesApis($this->aws);
        $this->services->useDnsResolver(new FakeDnsResolver());
        return [
            'connection' => $connection->publicId,
            'connection_id' => $connection->id,
            'domain' => $created->publicId,
            'domain_id' => $created->id,
            'from' => 'news@' . $domain,
        ];
    }

    /**
     * Sends through the service; $input is merged over a one-recipient text message from news@ the default domain.
     *
     * @param array<string, mixed> $input
     * @return array{submission_id: string, created: bool, messages: list<Message>}
     */
    protected function sendAs(Actor $actor, Tenant $tenant, array $input = [], ?string $idempotencyKey = null): array
    {
        return $this->services->messageService()->send($actor, $tenant->publicId, $input + [
            'from' => 'news@news-published.example',
            'to' => ['reader@example.org'],
            'subject' => 'Hello',
            'text' => 'Hi there',
        ], $idempotencyKey);
    }

    /** Runs the delivery lane until nothing is due; returns the jobs run. */
    protected function runDelivery(): int
    {
        return $this->services->worker(['delivery'])->run(drain: true);
    }

    /** @return array<string, mixed> */
    protected function messageRow(string $publicId): array
    {
        $row = $this->db->row('SELECT * FROM messages WHERE public_id = ?', [$publicId]);
        self::assertNotNull($row, "No message $publicId.");
        return $row;
    }

    protected function messageId(string $publicId): int
    {
        return (int) $this->messageRow($publicId)['id'];
    }

    /** @return list<string> the message's attempt states, in order */
    protected function attemptStates(string $publicId): array
    {
        return array_map('strval', $this->db->column('SELECT a.state FROM delivery_attempts a JOIN messages m ON m.id = a.message_id WHERE m.public_id = ? ORDER BY a.attempt', [$publicId]));
    }

    /** @return list<string> the message's event types, in order */
    protected function eventTypes(string $publicId): array
    {
        return array_map('strval', $this->db->column('SELECT e.type FROM delivery_events e JOIN messages m ON m.id = e.message_id WHERE m.public_id = ? ORDER BY e.id', [$publicId]));
    }
}
