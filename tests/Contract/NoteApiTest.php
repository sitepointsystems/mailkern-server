<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * A mailbox's notes (#741): read from mk-mail (a fake here; its Go side is tested in internal/jmapd, internal/pim and
 * cmd/mk-mail), for owners only with notes:read (the rule of contacts:read for personal content), read only, as plain
 * text, and every operation an MCP tool.
 */
final class NoteApiTest extends AppTestCase
{
    private const string NOTE = 'n0123456789abcdef01234567';

    private FakeMailboxData $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeMailboxData();
        $this->services->useMailboxData($this->mail);
    }

    public function testOnlyOwnersAndNamedKeys(): void
    {
        self::assertContains(Scope::NOTES_READ, Scope::ALL);
        self::assertContains(Scope::NOTES_READ, Role::scopes(Role::OWNER));
        self::assertNotContains(Scope::NOTES_READ, Role::scopes(Role::MEMBER));
        self::assertNotContains(Scope::NOTES_READ, Role::scopes(Role::VIEWER));
        self::assertNotContains(Scope::NOTES_READ, Scope::DEFAULT);
        self::assertSame('Read the mailboxes\' notes', Scope::LABELS[Scope::NOTES_READ]);

        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/notes";
        $this->mail->responder = static fn (string $call): array => match ($call) {
            'notes/list' => ['status' => 200, 'body' => ['notes' => [], 'total' => 0, 'next' => -1]],
            default => ['status' => 500, 'body' => []],
        };
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role));
            self::assertSame(403, $this->httpAs($session, 'GET', $base)->status, $role);
            self::assertSame(403, $this->httpAs($session, 'GET', "$base/" . self::NOTE)->status, $role);
        }
        // a key with the contacts but not the notes, a key of another tenant
        $contacts = $this->key($tenant, [Scope::CONTACTS_READ, Scope::MAILBOXES_READ], 'Contacts key')['secret'];
        self::assertSame(403, $this->http('GET', $base, $contacts)->status);
        $other = $this->key($this->tenant('Other'), [Scope::NOTES_READ], 'Theirs')['secret'];
        self::assertSame(404, $this->http('GET', $base, $other)->status);
        $reader = $this->key($tenant, [Scope::NOTES_READ], 'Notes key')['secret'];
        self::assertSame(200, $this->http('GET', $base, $reader)->status);
        $owner = $this->signIn($this->member($tenant, 'owner'));
        self::assertSame(200, $this->httpAs($owner, 'GET', $base)->status);
        // nobody's call reached mk-mail but the allowed ones
        self::assertSame(['notes/list', 'notes/list'], array_column($this->mail->calls, 0));
        // a mailbox of another tenant is not found through this one
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$tenant->publicId}/mailboxes/mbx_00000000000000000000000000/notes", $reader)->status);
    }

    public function testNotes(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $store = $this->db->row('SELECT t.mail_store_id, m.store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.public_id = ?', [$mailbox]);
        $secret = $this->key($tenant, [Scope::NOTES_READ], 'Notes key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/notes";

        $this->mail->answer('notes/list', 200, ['total' => 120, 'next' => 50, 'notes' => [
            ['note' => self::NOTE, 'uid' => '5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01', 'folder' => 'Notes/Work', 'title' => 'Plan', 'created' => 1796000000, 'modified' => 1796003600, 'size' => 512],
            ['note' => 'n' . str_repeat('f', 24), 'uid' => '', 'folder' => 'Notes', 'title' => 'No identifier', 'created' => 1796000000, 'modified' => 1796000000, 'size' => 100],
            ['note' => '../not-an-id', 'title' => 'dropped'],
        ]]);
        $list = $this->http('GET', $base, $secret, query: ['q' => ' plan ']);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('notes.list', 200, $list->data());
        $d = $list->data();
        self::assertSame(['o50', 120, 2], [$d['next_cursor'], $d['total'], count($d['data'])]);
        self::assertSame([self::NOTE, 'Plan', 'Notes/Work', '2026-11-30T00:53:20.000Z', '2026-11-30T01:53:20.000Z'], [$d['data'][0]['id'], $d['data'][0]['title'], $d['data'][0]['folder'], $d['data'][0]['created_at'], $d['data'][0]['updated_at']]);
        self::assertNull($d['data'][1]['uid']);
        self::assertSame(['notes/list', ['tenant' => $store['mail_store_id'], 'mailbox' => $store['store_id'], 'query' => 'plan', 'offset' => 0, 'limit' => 50]], end($this->mail->calls));

        $this->mail->answer('notes/list', 200, ['total' => 120, 'next' => -1, 'notes' => []]);
        $page = $this->http('GET', $base, $secret, query: ['cursor' => 'o50', 'limit' => '100']);
        self::assertSame([200, null], [$page->status, $page->data()['next_cursor']], $page->body);
        self::assertSame([50, 100], [end($this->mail->calls)[1]['offset'], end($this->mail->calls)[1]['limit']]);
        foreach ([['cursor' => '50'], ['limit' => '201'], ['limit' => '0'], ['q' => str_repeat('x', 201)]] as $bad) {
            self::assertSame(422, $this->http('GET', $base, $secret, query: $bad)->status, json_encode($bad));
        }

        $this->mail->answer('notes/get', 200, [
            'note' => self::NOTE, 'uid' => 'W-1', 'folder' => 'Notes/Work', 'title' => 'Plan', 'created' => 1796000000, 'modified' => 1796003600, 'size' => 512,
            'text' => "Plan\nStep one & two", 'truncated' => true,
            'attachments' => [['name' => 'sketch.png', 'type' => 'image/png', 'size' => 2048], ['name' => '', 'type' => 'application/octet-stream', 'size' => 1]],
        ]);
        $note = $this->http('GET', "$base/" . self::NOTE, $secret);
        self::assertSame(200, $note->status, $note->body);
        $this->assertMatchesResponseSchema('notes.get', 200, $note->data());
        $n = $note->data();
        self::assertSame(["Plan\nStep one & two", true, 'sketch.png', null, 'W-1'], [$n['text'], $n['truncated'], $n['attachments'][0]['name'], $n['attachments'][1]['name'], $n['uid']]);
        self::assertArrayNotHasKey('html', $n);
        self::assertSame(['note' => self::NOTE], array_diff_key(end($this->mail->calls)[1], ['tenant' => 1, 'mailbox' => 1]));

        // an id that is not one is not asked for; one mk-mail does not have is not found
        $calls = count($this->mail->calls);
        self::assertSame(404, $this->http('GET', "$base/not-a-note", $secret)->status);
        self::assertSame($calls, count($this->mail->calls));
        $this->mail->answer('notes/get', 404, ['error' => 'not_found']);
        self::assertSame(404, $this->http('GET', "$base/" . self::NOTE, $secret)->status);
        // an answer for another note is not passed on
        $this->mail->answer('notes/get', 200, ['note' => 'n' . str_repeat('0', 24), 'title' => 'Other']);
        self::assertSame(503, $this->http('GET', "$base/" . self::NOTE, $secret)->status);
        $this->mail->answer('notes/list', 503, ['error' => 'notes_unavailable']);
        self::assertSame([503, 'notes_unavailable'], [($r = $this->http('GET', $base, $secret))->status, $r->data()['code'] ?? null]);
        $this->mail->fail = true;
        self::assertSame([503, 'mail_server_unavailable'], [($r = $this->http('GET', $base, $secret))->status, $r->data()['code'] ?? null]);
    }

    public function testOverMcp(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $key = $this->key($tenant, [Scope::NOTES_READ], 'Agent key');
        $names = array_column($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list'], $key['actor'])['result']['tools'] ?? [], 'name');
        self::assertContains('notes_list', $names);
        self::assertContains('notes_get', $names);
        $call = function (string $name, array $arguments) use ($key): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $key['actor']);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $this->mail->answer('notes/list', 200, ['total' => 0, 'next' => -1, 'notes' => []]);
        $list = $call('notes_list', ['tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'q' => 'plan']);
        self::assertFalse($list['isError'] ?? false, json_encode($list) ?: '');
        self::assertSame(0, $list['structuredContent']['total']);
        $this->mail->answer('notes/get', 200, ['note' => self::NOTE, 'folder' => 'Notes', 'title' => 'Plan', 'text' => 'Plan', 'attachments' => []]);
        $one = $call('notes_get', ['tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'note' => self::NOTE]);
        self::assertFalse($one['isError'] ?? false, json_encode($one) ?: '');
        self::assertSame('Plan', $one['structuredContent']['text']);
    }

    private function mailbox(Tenant $tenant): string
    {
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'lists.example', Actor::system());
        $directory->addMailbox($tenant, 'inbox@lists.example', 'mailkern-mailbox-password', Actor::system());
        return (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['inbox@lists.example']);
    }
}
