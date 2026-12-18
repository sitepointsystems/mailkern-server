<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeHeldMail;

/**
 * The quarantine digest over HTTP and MCP (M6.4, work item #454): its frequency in the spam policy (spam_policy.update's
 * quarantine_digest, audited), and the digests a tenant's mailboxes got (quarantine_digests.list, quarantine:read),
 * against the schema; never another tenant's.
 */
final class QuarantineDigestApiTest extends AppTestCase
{
    private FakeHeldMail $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeHeldMail();
        $this->mail->responder = static fn (string $action, array $ids): array => $action === 'digest'
            ? ['status' => 200, 'body' => ['folder' => 'f-inbox', 'uid' => 3, 'repeated' => false]]
            : ['status' => 200, 'body' => ['subject' => 'Held', 'from' => [['email' => 'a@sender.example']]]];
        $this->services->useHeldMail($this->mail);
    }

    public function testTheFrequencyInTheSpamPolicy(): void
    {
        $tenant = $this->tenant('Acme');
        $key = $this->key($tenant, [Scope::SPAM_READ, Scope::SPAM_WRITE], 'Spam key');
        $path = "/v1/tenants/{$tenant->publicId}/spam-policy";

        $got = $this->http('GET', $path, $key['secret']);
        self::assertSame(200, $got->status, $got->body);
        $this->assertMatchesResponseSchema('spam_policy.get', 200, $got->data());
        self::assertSame('off', $got->data()['quarantine_digest']);

        $set = $this->http('PATCH', $path, $key['secret'], ['quarantine_digest' => 'weekly'], ['if-match' => '"v0"']);
        self::assertSame(200, $set->status, $set->body);
        $this->assertMatchesResponseSchema('spam_policy.update', 200, $set->data());
        self::assertSame(['weekly', 1, false], [$set->data()['quarantine_digest'], $set->data()['version'], $set->data()['dmarc_reports']]);
        self::assertSame([50, 100, 150], array_map(static fn ($v) => (int) round($v * 10), [$set->data()['tag'], $set->data()['quarantine'], $set->data()['reject']]), 'the thresholds keep their values');
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'spam_policy.digest_changed' ORDER BY id DESC LIMIT 1"), true);
        self::assertSame(['before' => 'off', 'after' => 'weekly'], $detail['quarantine_digest'] ?? null);

        foreach (['hourly', true, null, 1, ''] as $bad) {
            $r = $this->http('PATCH', $path, $key['secret'], ['quarantine_digest' => $bad], ['if-match' => '"v1"']);
            self::assertSame(422, $r->status, json_encode($bad) . ": {$r->body}");
        }
        // the same again changes nothing
        $same = $this->http('PATCH', $path, $key['secret'], ['quarantine_digest' => 'weekly'], ['if-match' => '"v1"']);
        self::assertSame([200, 1], [$same->status, $same->data()['version'] ?? null]);
        // spam:read alone may not change it
        $reader = $this->key($tenant, [Scope::SPAM_READ], 'Reader');
        self::assertSame(403, $this->http('PATCH', $path, $reader['secret'], ['quarantine_digest' => 'off'], ['if-match' => '"v1"'])->status);
    }

    public function testTheList(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailboxWithHeldMail($tenant, 'lists.example');
        $other = $this->tenant('Other');
        $this->mailboxWithHeldMail($other, 'other.example');
        self::assertSame(['sent' => 2, 'skipped' => 0, 'waiting' => 0], $this->services->quarantineDigestService()->run(new \DateTimeImmutable('2026-12-08 01:00:00', new \DateTimeZone('UTC'))));

        $key = $this->key($tenant, [Scope::QUARANTINE_READ], 'Quarantine key');
        $path = "/v1/tenants/{$tenant->publicId}/quarantine-digests";
        $list = $this->http('GET', $path, $key['secret']);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('quarantine_digests.list', 200, $list->data());
        $rows = $list->data()['data'];
        self::assertCount(1, $rows, 'only its own');
        self::assertSame(
            ['quarantine_digest', $mailbox, 'inbox@lists.example', 'daily', '2026-12-07', '2026-12-07', 1, 1, 'sent'],
            [$rows[0]['object'], $rows[0]['mailbox_id'], $rows[0]['mailbox_address'], $rows[0]['frequency'], $rows[0]['period_start'], $rows[0]['period_end'], $rows[0]['held'], $rows[0]['listed'], $rows[0]['state']],
        );
        self::assertCount(1, $this->http('GET', $path, $key['secret'], query: ['mailbox_id' => $mailbox])->data()['data']);
        self::assertCount(0, $this->http('GET', $path, $key['secret'], query: ['mailbox_id' => 'mbx_' . str_repeat('0', 26)])->data()['data']);
        self::assertSame(422, $this->http('GET', $path, $key['secret'], query: ['cursor' => 'nope'])->status);
        self::assertSame(422, $this->http('GET', $path, $key['secret'], query: ['limit' => '0'])->status);
        self::assertSame(422, $this->http('GET', $path, $key['secret'], query: ['mailbox_id' => 'x'])->status);
        $page = $this->http('GET', $path, $key['secret'], query: ['limit' => '1']);
        self::assertNull($page->data()['next_cursor']);

        // spam:read is not enough: the list names mailboxes' periods of held mail
        $spamOnly = $this->key($tenant, [Scope::SPAM_READ], 'Spam reader');
        self::assertSame(403, $this->http('GET', $path, $spamOnly['secret'])->status);
        // another tenant's key does not reach it
        $theirs = $this->key($other, [Scope::QUARANTINE_READ], 'Their key');
        self::assertSame(404, $this->http('GET', $path, $theirs['secret'])->status);

        // MCP
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'quarantine_digests_list', 'arguments' => ['tenant' => $tenant->publicId]]], $key['actor']);
        $result = json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        self::assertFalse($result['isError'] ?? false, json_encode($result) ?: '');
        self::assertSame($rows[0]['id'], $result['structuredContent']['data'][0]['id']);
    }

    /** A mailbox inbox@<domain> of the tenant with one message held on 2026-12-07 and the digest daily; returns its id. */
    private function mailboxWithHeldMail(Tenant $tenant, string $domain): string
    {
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, $domain, Actor::system());
        $directory->addMailbox($tenant, "inbox@$domain", 'mailkern-mailbox-password', Actor::system());
        $this->services->spamPolicyService()->update($this->operatorActor(), $tenant->publicId, 0, ['quarantine_digest' => 'daily']);
        $mailbox = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ["inbox@$domain"]);
        $store = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$mailbox]);
        $trace = 'tr_' . str_repeat($domain === 'lists.example' ? 'C' : 'D', 26) . '.1';
        $this->services->mailTrace()->ingest([(object) ['trace_id' => $trace, 'seq' => (1 << 20) + 1, 'at' => '2026-12-07T10:00:00Z', 'event' => 'quarantined', 'tenant' => $tenant->publicId,
            'data' => (object) ['mailbox' => $store, 'blob' => str_repeat('cd', 16), 'blob_size' => 120, 'verdict' => 'quarantine']]]);
        return $mailbox;
    }
}
