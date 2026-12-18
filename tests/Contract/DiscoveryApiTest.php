<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Kernel\Json;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailDiscovery;

/**
 * eDiscovery across a tenant (M8.4, #469): discovery.search and discovery.export, for the owners only with
 * discovery:read (the owner's yes of 2026-12-15), a case required and audited, over mk-mail's internal discovery
 * calls (a fake here; the Go side is tested in mailserver/internal/discovery).
 */
final class DiscoveryApiTest extends AppTestCase
{
    private const string BLOB_A = '0123456789abcdef0123456789abcdef';
    private const string BLOB_B = 'fedcba9876543210fedcba9876543210';

    private FakeMailDiscovery $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeMailDiscovery();
        $this->services->useMailDiscovery($this->mail);
    }

    /** @return array{one: array{id: string, store: string}, two: array{id: string, store: string}, shared: array{id: string, store: string}, store: string} */
    private function seed(Tenant $tenant, string $domain = 'mail.example.com'): array
    {
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, $domain, Actor::system());
        $directory->addMailbox($tenant, "one@$domain", 'mailkern-mailbox-password', Actor::system());
        $directory->addMailbox($tenant, "two@$domain", 'mailkern-mailbox-password', Actor::system());
        $this->services->sharedMailboxService()->create(Actor::system(), $tenant->publicId, ['address' => "team@$domain"]);
        $out = [];
        foreach (['one', 'two', 'team'] as $local) {
            $row = (array) $this->db->row('SELECT public_id, store_id FROM mailboxes WHERE address = ?', ["$local@$domain"]);
            $out[$local === 'team' ? 'shared' : $local] = ['id' => (string) $row['public_id'], 'store' => (string) $row['store_id']];
        }
        $out['store'] = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]);
        return $out;
    }

    /** @return list<string> */
    private function actions(Tenant $tenant): array
    {
        return array_map('strval', $this->db->column("SELECT action FROM audit_events WHERE tenant_id = ? AND action LIKE 'discovery.%' ORDER BY id", [$tenant->id]));
    }

    /** @return array<string, mixed> */
    private function lastDetail(Tenant $tenant): array
    {
        return Json::decodeObject((string) $this->db->value("SELECT detail FROM audit_events WHERE tenant_id = ? AND action LIKE 'discovery.%' ORDER BY id DESC LIMIT 1", [$tenant->id]));
    }

    public function testOnlyOwnersAndNamedKeys(): void
    {
        self::assertContains(Scope::DISCOVERY_READ, Scope::ALL);
        self::assertContains(Scope::DISCOVERY_READ, Role::scopes(Role::OWNER));
        self::assertNotContains(Scope::DISCOVERY_READ, Role::scopes(Role::MEMBER));
        self::assertNotContains(Scope::DISCOVERY_READ, Role::scopes(Role::VIEWER));
        self::assertNotContains(Scope::DISCOVERY_READ, Scope::DEFAULT);

        $tenant = $this->tenant('Acme');
        $this->seed($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/discovery/searches";
        $body = ['case' => 'Matter 2026-14'];
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role));
            self::assertSame(403, $this->httpAs($session, 'POST', $path, $body)->status, $role);
            self::assertSame(403, $this->httpAs($session, 'POST', "/v1/tenants/{$tenant->publicId}/discovery/exports", $body)->drain()->status, $role);
        }
        $mailboxes = $this->key($tenant, [Scope::MAILBOXES_READ, Scope::NOTES_READ, Scope::MAIL_TRACES_READ], 'Without discovery')['secret'];
        self::assertSame(403, $this->http('POST', $path, $mailboxes, $body)->status);
        $other = $this->key($this->tenant('Other'), [Scope::DISCOVERY_READ], 'Theirs')['secret'];
        self::assertSame(404, $this->http('POST', $path, $other, $body)->status);
        self::assertSame([], $this->mail->calls, 'no refused call reached the mail server');
        self::assertSame([], $this->actions($tenant), 'a refused call is not a search');

        $this->mail->answerSearch(200, ['hits' => [], 'next' => '', 'examined' => 0, 'unreadable' => 0]);
        $reader = $this->key($tenant, [Scope::DISCOVERY_READ], 'Discovery key')['secret'];
        self::assertSame(200, $this->http('POST', $path, $reader, $body)->status);
        $this->mail->answerSearch(200, ['hits' => [], 'next' => '', 'examined' => 0, 'unreadable' => 0]);
        $owner = $this->signIn($this->member($tenant, 'owner'));
        self::assertSame(200, $this->httpAs($owner, 'POST', $path, $body)->status);
        self::assertSame(['discovery.searched', 'discovery.searched'], $this->actions($tenant));
    }

    public function testSearchAcrossTheTenant(): void
    {
        $tenant = $this->tenant('Acme');
        $ids = $this->seed($tenant);
        // a deleted mailbox is searched too while its mail is kept
        $this->services->mailboxService()->delete(Actor::system(), $tenant->publicId, $ids['two']['id']);
        $secret = $this->key($tenant, [Scope::DISCOVERY_READ], 'Discovery key')['secret'];
        $cursor = $ids['one']['store'] . '.held.' . self::BLOB_B;
        $this->mail->answerSearch(200, ['hits' => [
            ['mailbox' => $ids['one']['store'], 'area' => 'folder', 'folder_id' => '11111111-1111-4111-8111-111111111111', 'folder' => 'INBOX', 'uid' => 7, 'blob' => self::BLOB_A,
                'internal_date' => 1767600000, 'size' => 1234, 'from' => 'Ann <ann@example.com>', 'to' => 'one@mail.example.com', 'subject' => 'Budget for the merger', 'sent' => 1767599000, 'has_attachment' => true],
            ['mailbox' => $ids['one']['store'], 'area' => 'held', 'folder' => 'Sent', 'blob' => self::BLOB_B, 'internal_date' => 1767600100, 'removed' => 1767700000, 'size' => 99,
                'from' => 'one@mail.example.com', 'to' => 'Carl <carl@example.com>', 'subject' => 'Shred it', 'has_attachment' => false],
            // never a mailbox that was not asked for
            ['mailbox' => '99999999-9999-4999-8999-999999999999', 'area' => 'folder', 'folder' => 'INBOX', 'uid' => 1, 'blob' => self::BLOB_A, 'internal_date' => 1, 'size' => 1],
        ], 'next' => $cursor, 'examined' => 5000, 'unreadable' => 1]);
        $res = $this->http('POST', "/v1/tenants/{$tenant->publicId}/discovery/searches", $secret, [
            'case' => ' Matter 2026-14 ', 'text' => 'merger', 'from' => 'ann', 'after' => '2026-01-01', 'before' => '2026-02-01T00:00:00Z', 'held' => 'include', 'limit' => 50,
        ]);
        self::assertSame(200, $res->status, $res->body);
        $this->assertMatchesResponseSchema('discovery.search', 200, $res->body);
        $data = $res->data();
        [$call, $sent] = $this->mail->calls[0];
        self::assertSame('search', $call);
        self::assertSame($ids['store'], $sent['tenant']);
        $stores = $sent['mailboxes'];
        sort($stores);
        $want = [$ids['one']['store'], $ids['two']['store'], $ids['shared']['store']];
        sort($want);
        self::assertSame($want, $stores, 'all the tenant\'s mailboxes, the shared and the deleted one included');
        self::assertSame(['merger', 'ann', 1767225600, 1769904000, 'include', 50], [$sent['text'], $sent['from'], $sent['after'], $sent['before'], $sent['held'], $sent['limit']]);
        self::assertArrayNotHasKey('cursor', $sent);

        self::assertSame(['Matter 2026-14', 3, 5000, 1], [$data['case'], $data['mailboxes'], $data['examined'], $data['unreadable']]);
        self::assertCount(2, $data['data']);
        [$a, $b] = $data['data'];
        self::assertSame([$ids['one']['id'], 'one@mail.example.com', 'user', 'folder', 'INBOX', 7, self::BLOB_A, 'Budget for the merger', true], [$a['mailbox_id'], $a['mailbox_address'], $a['mailbox_kind'], $a['area'], $a['folder'], $a['uid'], $a['ref'], $a['subject'], $a['has_attachment']]);
        self::assertSame(['held', 'Sent', null], [$b['area'], $b['folder'], $b['uid']]);
        self::assertNotNull($b['removed_at']);
        self::assertNull($a['removed_at']);

        // the cursor is opaque, and goes back to the mail server as it gave it
        self::assertIsString($data['next_cursor']);
        self::assertStringNotContainsString($ids['one']['store'], $data['next_cursor']);
        $this->mail->answerSearch(200, ['hits' => [], 'next' => '', 'examined' => 3, 'unreadable' => 0]);
        $next = $this->http('POST', "/v1/tenants/{$tenant->publicId}/discovery/searches", $secret, ['case' => 'Matter 2026-14', 'cursor' => $data['next_cursor']])->data();
        self::assertSame($cursor, $this->mail->calls[1][1]['cursor']);
        self::assertNull($next['next_cursor']);

        // the audit: the case, the query, the counts; never a subject or an address of a message
        $detail = (array) json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE tenant_id = ? AND action = 'discovery.searched' ORDER BY id LIMIT 1", [$tenant->id]), true);
        self::assertSame(['case' => 'Matter 2026-14', 'text' => 'merger', 'from' => 'ann', 'after' => '2026-01-01T00:00:00Z', 'before' => '2026-02-01T00:00:00Z', 'held' => 'include', 'mailboxes' => 3, 'scope' => 'all', 'hits' => 2, 'examined' => 5000, 'unreadable' => 1, 'more' => true], $detail);
        self::assertStringNotContainsString('Budget', (string) $this->db->value("SELECT GROUP_CONCAT(detail) FROM audit_events WHERE tenant_id = ?", [$tenant->id]));
        self::assertTrue($this->lastDetail($tenant)['continued']);
    }

    public function testListedMailboxesAndRefusals(): void
    {
        $tenant = $this->tenant('Acme');
        $ids = $this->seed($tenant);
        $theirs = $this->tenant('Other');
        $their = $this->seed($theirs, 'other.example.com');
        $secret = $this->key($tenant, [Scope::DISCOVERY_READ], 'Discovery key')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/discovery/searches";

        $this->mail->answerSearch(200, ['hits' => [], 'next' => '', 'examined' => 0, 'unreadable' => 0]);
        self::assertSame(200, $this->http('POST', $path, $secret, ['case' => 'C-1', 'mailboxes' => [$ids['shared']['id']]])->status);
        self::assertSame([$ids['shared']['store']], $this->mail->calls[0][1]['mailboxes']);
        self::assertSame('listed', $this->lastDetail($tenant)['scope']);

        // another tenant's mailbox answers as one that does not exist, and nothing reaches the mail server
        $res = $this->http('POST', $path, $secret, ['case' => 'C-1', 'mailboxes' => [$ids['one']['id'], $their['one']['id']]]);
        self::assertSame([404, 'not_found'], [$res->status, $res->data()['code']]);
        foreach ([
            'no case' => [[], null],
            'blank case' => [['case' => '   '], 'required'],
            'case on two lines' => [['case' => "a\nb"], 'required'],
            'bad date' => [['case' => 'C', 'after' => '2026-02-30'], 'format'],
            'no zone' => [['case' => 'C', 'after' => '2026-02-01T08:00'], 'format'],
            'reversed' => [['case' => 'C', 'after' => '2026-02-01', 'before' => '2026-01-01'], 'range'],
            'held' => [['case' => 'C', 'held' => 'all'], 'enum'],
            'limit' => [['case' => 'C', 'limit' => 501], null],
            'cursor' => [['case' => 'C', 'cursor' => 'd' . rtrim(base64_encode('../../etc'), '=')], 'format'],
            'unknown field' => [['case' => 'C', 'folder' => 'INBOX'], null],
            'empty list' => [['case' => 'C', 'mailboxes' => []], null],
        ] as $name => [$body, $code]) {
            $res = $this->http('POST', $path, $secret, $body === [] ? new \stdClass() : $body);
            self::assertSame(422, $res->status, "$name: $res->body");
            if ($code !== null) {
                self::assertContains($code, array_column($res->data()['errors'] ?? [], 'code'), "$name: $res->body");
            }
        }
        self::assertCount(1, $this->mail->calls, 'no refused search reached the mail server');

        // the mail server's own refusals and absence
        $this->mail->answerSearch(400, ['error' => 'invalid_cursor']);
        self::assertSame([422, 'invalid_cursor'], [($r = $this->http('POST', $path, $secret, ['case' => 'C']))->status, $r->data()['errors'][0]['code']]);
        $this->mail->answerSearch(400, ['error' => 'search_too_broad']);
        self::assertSame([422, 'search_too_broad'], [($r = $this->http('POST', $path, $secret, ['case' => 'C']))->status, $r->data()['errors'][0]['code']]);
        $this->mail->fail = true;
        self::assertSame([503, 'mail_server_unavailable'], [($r = $this->http('POST', $path, $secret, ['case' => 'C']))->status, $r->data()['code']]);
    }

    public function testATenantWithoutMailFindsNothingWithoutAskingTheMailServer(): void
    {
        $tenant = $this->tenant('Acme');
        $secret = $this->key($tenant, [Scope::DISCOVERY_READ], 'Discovery key')['secret'];
        $res = $this->http('POST', "/v1/tenants/{$tenant->publicId}/discovery/searches", $secret, ['case' => 'C-1']);
        self::assertSame(200, $res->status, $res->body);
        self::assertSame([[], 0, null], [$res->data()['data'], $res->data()['mailboxes'], $res->data()['next_cursor']]);
        self::assertSame([], $this->mail->calls);
        $export = $this->http('POST', "/v1/tenants/{$tenant->publicId}/discovery/exports", $secret, ['case' => 'C-1'])->drain();
        self::assertSame([409, 'no_mail_store'], [$export->status, $export->data()['code']]);
    }

    public function testExportStreamsTheZip(): void
    {
        $tenant = $this->tenant('Acme');
        $ids = $this->seed($tenant);
        $secret = $this->key($tenant, [Scope::DISCOVERY_READ], 'Discovery key')['secret'];
        $zip = "PK\x03\x04" . str_repeat("\x00\x01binary", 40) . 'manifest.json';
        $this->mail->answerExport(200, $zip);
        $res = $this->http('POST', "/v1/tenants/{$tenant->publicId}/discovery/exports", $secret, ['case' => 'Matter 7', 'subject' => 'merger', 'held' => 'only', 'limit' => 1000]);
        self::assertNotNull($res->stream, 'the ZIP is streamed, never held whole');
        self::assertSame('', $res->body);
        self::assertSame(['discovery.exported'], $this->actions($tenant), 'audited before the first byte');
        $drained = $res->drain();
        self::assertSame(200, $drained->status);
        self::assertSame($zip, $drained->body);
        self::assertSame('application/zip', $drained->headers['Content-Type']);
        self::assertMatchesRegularExpression('/^attachment; filename="ediscovery-[A-Za-z0-9_]+-\d{8}T\d{6}Z\.zip"$/', $drained->headers['Content-Disposition']);
        self::assertSame('no-store', $drained->headers['Cache-Control']);

        [$call, $sent] = $this->mail->calls[0];
        self::assertSame(['export', 'merger', 'only', 1000], [$call, $sent['subject'], $sent['held'], $sent['limit']]);
        // the manifest names the mailboxes as the API does
        self::assertSame(['id' => $ids['one']['id'], 'address' => 'one@mail.example.com'], $sent['labels'][$ids['one']['store']]);
        self::assertSame(['id' => $ids['shared']['id'], 'address' => 'team@mail.example.com'], $sent['labels'][$ids['shared']['store']]);
        $detail = $this->lastDetail($tenant);
        self::assertSame(['Matter 7', 'merger', 'only', 3, 'all'], [$detail['case'], $detail['subject'], $detail['held'], $detail['mailboxes'], $detail['scope']]);

        // a refusal of the mail server before the first byte is a problem, not a ZIP
        $this->mail->answerExport(400, '', ['error' => 'invalid_cursor']);
        $refused = $this->http('POST', "/v1/tenants/{$tenant->publicId}/discovery/exports", $secret, ['case' => 'Matter 7'])->drain();
        self::assertSame([422, 'invalid_cursor', 'application/problem+json'], [$refused->status, $refused->data()['errors'][0]['code'], $refused->headers['Content-Type']]);
        $this->mail->fail = true;
        $down = $this->http('POST', "/v1/tenants/{$tenant->publicId}/discovery/exports", $secret, ['case' => 'Matter 7'])->drain();
        self::assertSame([503, 'mail_server_unavailable'], [$down->status, $down->data()['code']]);
        // a refused export (a missing case) is refused before the audit and the mail server
        $calls = count($this->mail->calls);
        self::assertSame(422, $this->http('POST', "/v1/tenants/{$tenant->publicId}/discovery/exports", $secret, new \stdClass())->drain()->status);
        self::assertCount($calls, $this->mail->calls);
        self::assertSame(['discovery.exported', 'discovery.exported', 'discovery.exported'], $this->actions($tenant));
    }

    public function testSearchIsAToolAndExportIsNot(): void
    {
        $tenant = $this->tenant('Acme');
        $this->seed($tenant);
        $actor = $this->key($tenant, [Scope::DISCOVERY_READ], 'Tool key')['actor'];
        $tools = array_column($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list'], $actor)['result']['tools'], 'name');
        self::assertContains('discovery_search', $tools);
        self::assertNotContains('discovery_export', $tools);
        $this->mail->answerSearch(200, ['hits' => [], 'next' => '', 'examined' => 0, 'unreadable' => 0]);
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 2, 'method' => 'tools/call', 'params' => ['name' => 'discovery_search', 'arguments' => ['tenant' => $tenant->publicId, 'case' => 'C-9', 'text' => 'merger']]], $actor);
        self::assertFalse($answer['result']['isError'], (string) json_encode($answer));
        self::assertSame('C-9', $answer['result']['structuredContent']['case']);
    }
}
