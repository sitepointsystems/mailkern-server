<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/** /v1/tenants/{tenant}/members over HTTP: an owner's session and a tenant key, every response against the contract. */
final class MembersApiTest extends AppTestCase
{
    public function testAnOwnerManagesTheMembersOfTheirTenantThroughTheWholeLifecycle(): void
    {
        $tenant = $this->tenant();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $person = $this->plainUser('pat@example.com');
        $base = "/v1/tenants/{$tenant->publicId}/members";

        $created = $this->httpAs($owner, 'POST', $base, ['email' => 'pat@example.com', 'role' => 'viewer']);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('members.create', 201, $created->data());
        self::assertSame('"v1"', $created->headers['ETag']);
        $id = $created->data()['id'];
        self::assertSame([$tenant->publicId, $person->publicId, 'viewer', [Scope::API_KEYS_READ, Scope::AUDIT_READ, Scope::MEMBERS_READ, Scope::SES_CONNECTIONS_READ, Scope::DOMAINS_READ, Scope::SUPPRESSIONS_READ, Scope::MESSAGES_READ, Scope::WEBHOOKS_READ, Scope::USAGE_READ, Scope::TENANTS_READ, Scope::MAIL_DOMAINS_READ, Scope::MAILBOXES_READ, Scope::SPAM_READ, Scope::MAIL_TRACES_READ, Scope::QUARANTINE_READ]], [$created->data()['tenant_id'], $created->data()['user_id'], $created->data()['role'], $created->data()['scopes']]);

        $got = $this->httpAs($owner, 'GET', "$base/$id");
        self::assertSame(200, $got->status);
        $this->assertMatchesResponseSchema('members.get', 200, $got->data());

        $list = $this->httpAs($owner, 'GET', $base, query: ['q' => 'pat@']);
        self::assertSame([$id], array_column($list->data()['data'], 'id'));
        $this->assertMatchesResponseSchema('members.list', 200, $list->data());

        self::assertSame(428, $this->httpAs($owner, 'PATCH', "$base/$id", ['role' => 'member'])->status);
        $updated = $this->httpAs($owner, 'PATCH', "$base/$id", ['role' => 'member'], ['If-Match' => $got->headers['ETag']]);
        self::assertSame(200, $updated->status, $updated->body);
        self::assertSame(['member', 2], [$updated->data()['role'], $updated->data()['version']]);
        $this->assertMatchesResponseSchema('members.update', 200, $updated->data());
        self::assertSame(412, $this->httpAs($owner, 'PATCH', "$base/$id", ['role' => 'viewer'], ['If-Match' => '"v1"'])->status);

        $deleted = $this->httpAs($owner, 'DELETE', "$base/$id");
        self::assertSame(200, $deleted->status);
        $this->assertMatchesResponseSchema('members.delete', 200, $deleted->data());
        $patSession = $this->signIn($person);
        self::assertSame(403, $this->httpAs($patSession, 'GET', $base)->status, 'A removed member with no other tenant is no member at all.');

        $restored = $this->httpAs($owner, 'POST', "$base/$id/restore");
        self::assertSame(200, $restored->status);
        $this->assertMatchesResponseSchema('members.restore', 200, $restored->data());
        self::assertSame(200, $this->httpAs($patSession, 'GET', $base)->status, 'Restoring gives the access back at once.');

        $this->httpAs($owner, 'DELETE', "$base/$id");
        $preview = $this->httpAs($owner, 'POST', "$base/$id/permanent-delete/preview");
        self::assertSame(200, $preview->status);
        $this->assertMatchesResponseSchema('members.permanent_delete_preview', 200, $preview->data());
        self::assertSame(428, $this->httpAs($owner, 'DELETE', "$base/$id/permanent")->status);
        $gone = $this->httpAs($owner, 'DELETE', "$base/$id/permanent", headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']]);
        self::assertSame(204, $gone->status, $gone->body);
        self::assertSame(404, $this->httpAs($owner, 'GET', "$base/$id")->status);
    }

    public function testTheRulesAnswerWithProblemsTheContractDescribes(): void
    {
        $tenant = $this->tenant();
        $ownerUser = $this->member($tenant, 'owner', 'owner@example.com');
        $owner = $this->signIn($ownerUser);
        $base = "/v1/tenants/{$tenant->publicId}/members";
        $ownMembership = (string) $this->db->value('SELECT public_id FROM memberships WHERE user_id = ?', [$ownerUser->id]);

        $cases = [
            ['POST', $base, ['email' => 'nobody@example.com'], 422, 'validation_failed', 'members.create'],
            ['POST', $base, ['email' => 'owner@example.com'], 422, 'validation_failed', 'members.create'],
            ['POST', $base, ['email' => 'pat@example.com', 'role' => 'admin'], 422, 'validation_failed', 'members.create'],
            ['POST', $base, ['email' => 'pat@example.com', 'user_id' => 'usr_x'], 422, 'validation_failed', 'members.create'],
            ['DELETE', "$base/$ownMembership", null, 409, 'last_owner', 'members.delete'],
            ['PATCH', "$base/$ownMembership", ['role' => 'viewer'], 409, 'last_owner', 'members.update'],
            ['GET', "$base/mem_00000000000000000000000000", null, 404, 'not_found', 'members.get'],
        ];
        foreach ($cases as [$method, $path, $body, $status, $code, $operation]) {
            $response = $this->httpAs($owner, $method, $path, $body, ['If-Match' => '"v1"']);
            self::assertSame([$status, $code], [$response->status, $response->data()['code'] ?? null], "$method $path " . json_encode($body) . ': ' . $response->body);
            $this->assertMatchesResponseSchema($operation, $status, $response->data());
        }
    }

    public function testAKeyWithTheMembersScopesManagesMembersButCannotMakeOwners(): void
    {
        $tenant = $this->tenant();
        $this->member($tenant, 'owner');
        $key = $this->key($tenant, [Scope::MEMBERS_READ, Scope::MEMBERS_WRITE, Scope::API_KEYS_READ, Scope::API_KEYS_WRITE, Scope::AUDIT_READ, Scope::SES_CONNECTIONS_READ, Scope::DOMAINS_READ, Scope::SUPPRESSIONS_READ, Scope::SUPPRESSIONS_WRITE, Scope::MESSAGES_READ, Scope::MESSAGES_WRITE, Scope::SMTP_SEND, Scope::WEBHOOKS_READ, Scope::USAGE_READ, Scope::TENANTS_READ, Scope::MAIL_DOMAINS_READ, Scope::MAILBOXES_READ, Scope::SPAM_READ, Scope::AI_USE, Scope::MAIL_TRACES_READ, Scope::QUARANTINE_READ]);
        $this->plainUser('pat@example.com');
        $base = "/v1/tenants/{$tenant->publicId}/members";

        $refused = $this->http('POST', $base, $key['secret'], ['email' => 'pat@example.com', 'role' => 'owner']);
        self::assertSame([403, 'role_escalation'], [$refused->status, $refused->data()['code']]);
        $created = $this->http('POST', $base, $key['secret'], ['email' => 'pat@example.com']);
        self::assertSame([201, 'member'], [$created->status, $created->data()['role']], $created->body);
        $noDelete = $this->http('DELETE', "$base/{$created->data()['id']}", $key['secret']);
        self::assertSame([403, 'missing_scope'], [$noDelete->status, $noDelete->data()['code']]);
    }

    public function testMeListsThePersonsTenantsAndRolesAndTenantsTellWhetherTheySend(): void
    {
        $a = $this->tenant('Alpha');
        $b = $this->tenant('Beta');
        $person = $this->member($a, 'viewer');
        $this->services->membershipService()->create($this->operatorActor(), $b->publicId, ['email' => $person->email, 'role' => 'owner']);
        $session = $this->signIn($person);

        $me = $this->httpAs($session, 'GET', '/v1/me');
        $this->assertMatchesResponseSchema('me.get', 200, $me->data());
        self::assertSame([[$a->publicId, 'Alpha', 'viewer'], [$b->publicId, 'Beta', 'owner']], array_map(static fn (array $m): array => [$m['tenant_id'], $m['tenant_name'], $m['role']], $me->data()['memberships']));
        self::assertSame([], $me->data()['scopes'], 'A member holds scopes per tenant, not across the platform.');

        $op = $this->operatorSession();
        $this->httpAs($op, 'PATCH', "/v1/tenants/{$a->publicId}", ['status' => 'suspended'], ['If-Match' => '"v1"']);
        $tenant = $this->httpAs($op, 'GET', "/v1/tenants/{$a->publicId}");
        $this->assertMatchesResponseSchema('tenants.get', 200, $tenant->data());
        self::assertSame(['allowed' => false, 'reason' => 'tenant_suspended'], $tenant->data()['sending']);
        self::assertSame(['allowed' => true, 'reason' => null], $this->httpAs($op, 'GET', "/v1/tenants/{$b->publicId}")->data()['sending']);

        $this->httpAs($op, 'DELETE', "/v1/tenants/{$b->publicId}");
        self::assertSame([$a->publicId], array_column($this->httpAs($session, 'GET', '/v1/me')->data()['memberships'], 'tenant_id'), 'A deleted tenant leaves the list.');
    }
}
