<?php

declare(strict_types=1);

namespace Mailkern\Tests\Isolation;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The mail trace (work item #415): a message to two tenants is copied to each, and each reads only its own copy; a
 * tenant's search never finds another tenant's mail, by address, Message-ID or id; erasing one tenant takes only
 * its copy.
 */
final class MailTraceIsolationTest extends AppTestCase
{
    private const string CONN = 'tr_FGHIJKLMNOPQRSTUVWXYZ23456';

    private function mailTenant(string $name, string $domain): Tenant
    {
        $tenant = $this->tenant($name);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, $domain, Actor::system());
        $directory->addMailbox($tenant, "one@$domain", 'mailkern-mailbox-password', Actor::system());
        return $tenant;
    }

    /** @param array<string, mixed> $data */
    private static function event(string $trace, int $seq, string $event, string $address = '', array $data = []): \stdClass
    {
        $e = ['trace_id' => $trace, 'seq' => $seq, 'at' => sprintf('2026-12-06T12:00:%02dZ', $seq), 'event' => $event, 'data' => (object) $data];
        if ($address !== '') {
            $e['address'] = $address;
        }
        return (object) $e;
    }

    public function testEachTenantReadsItsOwnCopyOnly(): void
    {
        $a = $this->mailTenant('Tenant A', 'a.example.com');
        $b = $this->mailTenant('Tenant B', 'b.example.net');
        $trace = $this->services->mailTrace();
        $shared = self::CONN . '.1';
        $onlyB = self::CONN . '.2';
        $trace->ingest([
            self::event(self::CONN, 1, 'connected', data: ['remote_ip' => '192.0.2.40']),
            self::event($shared, 1, 'mail_from', 'sender@example.org'),
            self::event($shared, 2, 'rcpt', 'one@a.example.com', ['code' => 250]),
            self::event($shared, 3, 'rcpt', 'one@b.example.net', ['code' => 250]),
            self::event($shared, 4, 'spam_verdict', data: ['outcome' => 'accept', 'message_id' => 'shared@example.org']),
            self::event($onlyB, 1, 'mail_from', 'secret-sender@example.org'),
            self::event($onlyB, 2, 'rcpt', 'one@b.example.net', ['code' => 250]),
            self::event($onlyB, 3, 'spam_verdict', data: ['outcome' => 'quarantine', 'message_id' => 'only-b@example.org']),
        ]);

        self::assertSame([$shared], array_column($trace->search($a->id, [], 25, null)->items, 'trace_id'));
        self::assertSame([$onlyB, $shared], array_column($trace->search($b->id, [], 25, null)->items, 'trace_id'));
        // A finds none of B's mail, by any filter, and cannot open it by its id.
        // B's recipient is not even in A's copy of the message they share.
        foreach ([[['sender' => 'secret-sender@example.org'], [$onlyB]], [['recipient' => 'one@b.example.net'], [$onlyB, $shared]], [['message_id' => 'only-b@example.org'], [$onlyB]], [['outcome' => 'quarantine'], [$onlyB]]] as [$filters, $forB]) {
            self::assertSame([], $trace->search($a->id, $filters, 25, null)->items, json_encode($filters));
            self::assertSame($forB, array_column($trace->search($b->id, $filters, 25, null)->items, 'trace_id'), json_encode($filters));
        }
        self::assertNull($trace->get($a->id, $onlyB));
        self::assertNotNull($trace->get($b->id, $onlyB));
        // Through the API, A's own key with every scope gets nothing of B's.
        $secretA = $this->key($a, Scope::ALL, 'A key')['secret'];
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$a->publicId}/mail-traces/$onlyB", $secretA)->status);
        self::assertContains($this->http('GET', "/v1/tenants/{$b->publicId}/mail-traces/$onlyB", $secretA)->status, [403, 404]);

        // Erasing A takes its copy (the foreign key); B keeps its own, the shared message included.
        $before = (int) $this->db->value('SELECT COUNT(*) FROM mail_trace_events WHERE tenant_id = ?', [$b->id]);
        $this->db->execute('DELETE FROM tenants WHERE id = ?', [$a->id]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_trace_events WHERE tenant_id = ?', [$a->id]));
        self::assertSame($before, (int) $this->db->value('SELECT COUNT(*) FROM mail_trace_events WHERE tenant_id = ?', [$b->id]));
        self::assertSame(4, count($trace->get($b->id, $shared)['events'] ?? []));
    }
}
