<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/**
 * /v1/tenants/{tenant}/shared-mailboxes (M8.2b, work item #941) over HTTP with a tenant's API key and over MCP: every
 * status the contract names, each body checked against its schema, the audit events, and that a shared mailbox is
 * neither a mailbox that logs in nor reachable through the mailboxes resource.
 */
final class SharedMailboxApiTest extends AppTestCase
{
    private const string MAILBOX_PASSWORD = 'mailkern-first-password';

    public function testTheSharedMailboxLifecycleOverHttp(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->key($tenant, Scope::ALL, 'Mail key')['secret'];
        $actor = $this->operatorActor();
        $this->services->mailDomainService()->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        $one = $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD]);
        $two = $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => 'two@mail.example.com', 'password' => self::MAILBOX_PASSWORD]);
        $other = $this->tenant('Other Co');
        $this->services->mailDomainService()->create($actor, $other->publicId, ['domain' => 'other.example.net']);
        $theirs = $this->services->mailboxService()->create($actor, $other->publicId, ['address' => 'x@other.example.net', 'password' => self::MAILBOX_PASSWORD]);
        $base = "/v1/tenants/{$tenant->publicId}/shared-mailboxes";

        // refused: no address, a bad one, another tenant's domain, a mailbox's address, a member who is no mailbox of the tenant
        $refusals = [
            [[], 422],
            [['address' => 'not an address'], 422],
            [['address' => 'team@other.example.net'], 422],
            [['address' => 'one@mail.example.com'], 409],
            [['address' => 'team@mail.example.com', 'members' => ['nobody@mail.example.com']], 422],
            [['address' => 'team@mail.example.com', 'members' => ['x@other.example.net']], 422],
            [['address' => 'team@mail.example.com', 'password' => self::MAILBOX_PASSWORD], 422],
            [['address' => 'team@mail.example.com', 'members' => array_map(static fn (int $i): string => "m$i@mail.example.com", range(0, 1000))], 422],
        ];
        foreach ($refusals as [$body, $status]) {
            $r = $this->http('POST', $base, $secret, $body);
            self::assertSame($status, $r->status, json_encode($body) . ' ' . $r->body);
            $this->assertMatchesResponseSchema('shared_mailboxes.create', $status, $r->data());
        }

        $created = $this->http('POST', $base, $secret, ['address' => 'Team@mail.example.com', 'members' => ['TWO@mail.example.com', 'one@mail.example.com', 'two@mail.example.com'], 'quota' => ['messages' => 1000]]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('shared_mailboxes.create', 201, $created->data());
        $shared = $created->data();
        self::assertSame(['team@mail.example.com', ['one@mail.example.com', 'two@mail.example.com'], 2, ['bytes' => null, 'messages' => 1000]], [$shared['address'], $shared['members'], $shared['member_count'], $shared['quota']]);
        $path = "$base/{$shared['id']}";

        // It receives mail, never logs in, and is not one of the mailboxes resource's.
        self::assertSame($shared['id'], $this->services->mailDirectory()->recipient('team@mail.example.com')?->publicId);
        $this->assertRefused(fn () => $this->services->mailDirectory()->authenticate('team@mail.example.com', '!', 'imap'), 401, 'unauthenticated');
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$tenant->publicId}/mailboxes/{$shared['id']}", $secret)->status);
        self::assertNotContains($shared['id'], array_column($this->http('GET', "/v1/tenants/{$tenant->publicId}/mailboxes", $secret)->data()['data'], 'id'));
        self::assertSame(409, $this->http('POST', "/v1/tenants/{$tenant->publicId}/mailboxes", $secret, ['address' => 'team@mail.example.com', 'password' => self::MAILBOX_PASSWORD])->status);
        self::assertSame(409, $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/mailboxes/{$one->publicId}", $secret, ['aliases' => ['team@mail.example.com']], ['If-Match' => '"v1"'])->status);
        $asMember = $this->http('POST', $base, $secret, ['address' => 'desk@mail.example.com', 'members' => ['team@mail.example.com']]);
        self::assertSame([422, 'not_a_mailbox'], [$asMember->status, $asMember->data()['errors'][0]['code'] ?? null], 'a shared mailbox is no member');

        $list = $this->http('GET', $base, $secret);
        self::assertSame([200, [$shared['id']]], [$list->status, array_column($list->data()['data'], 'id')]);
        $this->assertMatchesResponseSchema('shared_mailboxes.list', 200, $list->data());
        $get = $this->http('GET', $path, $secret);
        self::assertSame([200, '"v1"'], [$get->status, $get->headers['ETag'] ?? null]);
        $this->assertMatchesResponseSchema('shared_mailboxes.get', 200, $get->data());
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$other->publicId}/shared-mailboxes/{$shared['id']}", $this->key($other, Scope::ALL, 'Theirs')['secret'])->status, 'another tenant does not see it');
        self::assertSame(404, $this->http('GET', "$base/{$one->publicId}", $secret)->status, 'a mailbox is not a shared one');

        // update: the version is required and must be current; members whole; the audit names what changed
        self::assertSame(428, $this->http('PATCH', $path, $secret, ['members' => []])->status);
        self::assertSame(412, $this->http('PATCH', $path, $secret, ['members' => []], ['If-Match' => '"v9"'])->status);
        $readOnly = $this->http('PATCH', $path, $secret, ['address' => 'desk@mail.example.com'], ['If-Match' => '"v1"']);
        self::assertSame(422, $readOnly->status);
        $this->assertMatchesResponseSchema('shared_mailboxes.update', 422, $readOnly->data());
        $updated = $this->http('PATCH', $path, $secret, ['members' => ['one@mail.example.com'], 'quota' => ['messages' => null]], ['If-Match' => '"v1"']);
        self::assertSame([200, '"v2"', ['one@mail.example.com'], null], [$updated->status, $updated->headers['ETag'] ?? null, $updated->data()['members'], $updated->data()['quota']['messages']], $updated->body);
        $this->assertMatchesResponseSchema('shared_mailboxes.update', 200, $updated->data());
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'shared_mailbox.updated' ORDER BY id DESC LIMIT 1"), true);
        self::assertSame(['added' => [], 'removed' => ['two@mail.example.com']], $detail['members'] ?? null);
        self::assertSame('"v2"', $this->http('PATCH', $path, $secret, ['members' => ['one@mail.example.com']], ['If-Match' => '"v2"'])->headers['ETag'] ?? null, 'the same list: nothing changed');

        // add and remove one member, by id or address
        $added = $this->http('POST', "$path/members", $secret, ['mailbox' => $two->publicId]);
        self::assertSame([200, ['one@mail.example.com', 'two@mail.example.com']], [$added->status, $added->data()['members']], $added->body);
        $this->assertMatchesResponseSchema('shared_mailboxes.add_member', 200, $added->data());
        self::assertSame($added->data()['version'], $this->http('POST', "$path/members", $secret, ['mailbox' => 'two@mail.example.com'])->data()['version'], 'already a member: nothing changes');
        foreach ([['mailbox' => $theirs->publicId], ['mailbox' => $shared['id']], ['mailbox' => 'nobody@mail.example.com'], []] as $body) {
            $bad = $this->http('POST', "$path/members", $secret, $body);
            self::assertSame(422, $bad->status, json_encode($body) . ' ' . $bad->body);
            $this->assertMatchesResponseSchema('shared_mailboxes.add_member', 422, $bad->data());
        }
        $removed = $this->http('DELETE', "$path/members/two@mail.example.com", $secret);
        self::assertSame([200, ['one@mail.example.com']], [$removed->status, $removed->data()['members']], $removed->body);
        $this->assertMatchesResponseSchema('shared_mailboxes.remove_member', 200, $removed->data());
        $notMember = $this->http('DELETE', "$path/members/{$two->publicId}", $secret);
        self::assertSame(404, $notMember->status);
        $this->assertMatchesResponseSchema('shared_mailboxes.remove_member', 404, $notMember->data());
        self::assertSame(
            ['shared_mailbox.created', 'shared_mailbox.updated', 'shared_mailbox.member_added', 'shared_mailbox.member_removed'],
            array_map('strval', $this->db->column("SELECT action FROM audit_events WHERE action LIKE 'shared_mailbox.%' ORDER BY id")),
        );

        // delete: mail to it is refused, its members stay; edits wait for a restore; restore brings it back
        $deleted = $this->http('DELETE', $path, $secret);
        self::assertSame(200, $deleted->status);
        $this->assertMatchesResponseSchema('shared_mailboxes.delete', 200, $deleted->data());
        self::assertNull($this->services->mailDirectory()->recipient('team@mail.example.com'));
        self::assertSame([409, 'deleted'], [$this->http('POST', "$path/members", $secret, ['mailbox' => $two->publicId])->status, $this->http('POST', "$path/members", $secret, ['mailbox' => $two->publicId])->data()['code'] ?? null]);
        self::assertSame([$shared['id']], array_column($this->http('GET', $base, $secret, null, [], ['state' => 'deleted'])->data()['data'], 'id'));
        $restored = $this->http('POST', "$path/restore", $secret);
        self::assertSame([200, ['one@mail.example.com']], [$restored->status, $restored->data()['members']], $restored->body);
        $this->assertMatchesResponseSchema('shared_mailboxes.restore', 200, $restored->data());
        self::assertSame(409, $this->http('POST', "$path/restore", $secret)->status);

        // erasing a member mailbox names its memberships; erasing the shared mailbox names its members
        $this->services->mailboxService()->delete($actor, $tenant->publicId, $one->publicId);
        $memberPlan = $this->services->mailboxService()->previewHardDelete($actor, $tenant->publicId, $one->publicId);
        self::assertSame(1, array_column($memberPlan['will_delete'], 'count', 'type')['mailbox_member'] ?? null, json_encode($memberPlan));
        self::assertSame([], $this->http('GET', $path, $secret)->data()['members'], 'a deleted member is not shown');
        $this->services->mailboxService()->restore($actor, $tenant->publicId, $one->publicId);

        self::assertSame(409, $this->http('POST', "$path/permanent-delete/preview", $secret)->status, 'delete it first');
        $this->http('DELETE', $path, $secret);
        $preview = $this->http('POST', "$path/permanent-delete/preview", $secret);
        self::assertSame(200, $preview->status, $preview->body);
        $this->assertMatchesResponseSchema('shared_mailboxes.permanent_delete_preview', 200, $preview->data());
        self::assertSame(1, array_column($preview->data()['will_delete'], 'count', 'type')['mailbox_member'] ?? null, $preview->body);
        self::assertSame(428, $this->http('DELETE', "$path/permanent", $secret)->status);
        self::assertSame(204, $this->http('DELETE', "$path/permanent", $secret, null, ['Mailkern-Confirm' => (string) $preview->data()['confirm_token']])->status);
        self::assertSame([0, 404], [(int) $this->db->value('SELECT COUNT(*) FROM mailbox_members'), $this->http('GET', $path, $secret)->status]);
        self::assertSame('one@mail.example.com', $this->services->mailDirectory()->authenticate('one@mail.example.com', self::MAILBOX_PASSWORD, 'imap')->address, 'the member mailbox stays');
    }

    public function testMembersAndViewersReadButDoNotChangeSharedMailboxes(): void
    {
        $tenant = $this->tenant('Mail Co');
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $base = "/v1/tenants/{$tenant->publicId}/shared-mailboxes";
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role, "$role@mail-co.example"));
            self::assertSame(200, $this->httpAs($session, 'GET', $base)->status);
            $refused = $this->httpAs($session, 'POST', $base, ['address' => 'team@mail.example.com']);
            self::assertSame([403, 'missing_scope'], [$refused->status, $refused->data()['code'] ?? null], $role);
        }
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@mail-co.example'));
        self::assertSame(201, $this->httpAs($owner, 'POST', $base, ['address' => 'team@mail.example.com'])->status);
    }

    public function testTheToolsOverMcp(): void
    {
        $tenant = $this->tenant('Mail Co');
        $actor = $this->key($tenant, Scope::ALL, 'Mail key')['actor'];
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $one = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD]);
        $call = function (string $name, array $arguments) use ($actor): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $actor);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $names = array_column(json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list'], $actor), JSON_THROW_ON_ERROR), true)['result']['tools'], 'name');
        foreach (['list', 'create', 'get', 'update', 'add_member', 'remove_member', 'delete', 'restore', 'delete_permanently'] as $verb) {
            self::assertContains("shared_mailboxes_$verb", $names);
        }

        $created = $call('shared_mailboxes_create', ['tenant' => $tenant->publicId, 'address' => 'team@mail.example.com']);
        self::assertFalse($created['isError'] ?? false, json_encode($created));
        $id = $created['structuredContent']['id'];
        $added = $call('shared_mailboxes_add_member', ['tenant' => $tenant->publicId, 'shared_mailbox' => $id, 'mailbox' => $one->publicId]);
        self::assertSame(['one@mail.example.com'], $added['structuredContent']['members'] ?? null, json_encode($added));
        $updated = $call('shared_mailboxes_update', ['tenant' => $tenant->publicId, 'shared_mailbox' => $id, 'version' => 2, 'members' => []]);
        self::assertSame([3, []], [$updated['structuredContent']['version'] ?? null, $updated['structuredContent']['members'] ?? null], json_encode($updated));
        $call('shared_mailboxes_add_member', ['tenant' => $tenant->publicId, 'shared_mailbox' => $id, 'mailbox' => 'one@mail.example.com']);
        self::assertSame([], $call('shared_mailboxes_remove_member', ['tenant' => $tenant->publicId, 'shared_mailbox' => $id, 'member' => 'one@mail.example.com'])['structuredContent']['members'] ?? null);
        self::assertSame([$id], array_column($call('shared_mailboxes_list', ['tenant' => $tenant->publicId])['structuredContent']['data'], 'id'));
        self::assertSame('team@mail.example.com', $call('shared_mailboxes_get', ['tenant' => $tenant->publicId, 'shared_mailbox' => $id])['structuredContent']['address'] ?? null);
        self::assertNotNull($call('shared_mailboxes_delete', ['tenant' => $tenant->publicId, 'shared_mailbox' => $id])['structuredContent']['deleted_at']);
        self::assertNull($call('shared_mailboxes_restore', ['tenant' => $tenant->publicId, 'shared_mailbox' => $id])['structuredContent']['deleted_at']);
        $call('shared_mailboxes_delete', ['tenant' => $tenant->publicId, 'shared_mailbox' => $id]);
        $token = $call('shared_mailboxes_delete_permanently', ['tenant' => $tenant->publicId, 'shared_mailbox' => $id])['structuredContent']['confirm_token'] ?? null;
        self::assertIsString($token);
        $call('shared_mailboxes_delete_permanently', ['tenant' => $tenant->publicId, 'shared_mailbox' => $id, 'confirm_token' => $token]);
        self::assertSame(404, $call('shared_mailboxes_get', ['tenant' => $tenant->publicId, 'shared_mailbox' => $id])['structuredContent']['status']);
    }
}
