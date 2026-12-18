<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/** /v1/audit-events: operators read everything, a key its own tenant's trail only. */
final class AuditApiTest extends AppTestCase
{
    public function testAKeyReadsOnlyItsTenantsTrail(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $key = $this->key($mine, [Scope::AUDIT_READ]);
        $this->key($theirs);
        $theirEvent = (string) $this->db->value('SELECT public_id FROM audit_events WHERE tenant_id = ? LIMIT 1', [$theirs->id]);

        $list = $this->http('GET', '/v1/audit-events', $key['secret']);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('audit_events.list', 200, $list->data());
        self::assertNotEmpty($list->data()['data']);
        self::assertSame([$mine->publicId], array_values(array_unique(array_column($list->data()['data'], 'tenant_id'))));

        $foreign = $this->http('GET', "/v1/audit-events/$theirEvent", $key['secret']);
        self::assertSame(404, $foreign->status);
        $this->assertMatchesResponseSchema('audit_events.get', 404, $foreign->data());
        $asking = $this->http('GET', '/v1/audit-events', $key['secret'], query: ['tenant' => $theirs->publicId]);
        self::assertSame([$mine->publicId], array_values(array_unique(array_column($asking->data()['data'], 'tenant_id'))), 'A key cannot widen its view with ?tenant=.');
    }

    public function testOperatorsReadEveryTenantFilterAndPage(): void
    {
        $op = $this->operatorSession();
        $a = $this->tenant('A');
        $this->tick();
        $b = $this->tenant('B');
        $this->tick();
        $this->key($b);

        $all = $this->httpAs($op, 'GET', '/v1/audit-events', query: ['limit' => '2']);
        self::assertSame(200, $all->status);
        self::assertCount(2, $all->data()['data']);
        self::assertNotNull($all->data()['next_cursor']);
        $next = $this->httpAs($op, 'GET', '/v1/audit-events', query: ['limit' => '2', 'cursor' => $all->data()['next_cursor']]);
        self::assertNotContains($all->data()['data'][0]['id'], array_column($next->data()['data'], 'id'));

        $onlyA = $this->httpAs($op, 'GET', '/v1/audit-events', query: ['tenant' => $a->publicId]);
        self::assertSame(['tenant.created'], array_column($onlyA->data()['data'], 'action'));
        $created = $this->httpAs($op, 'GET', '/v1/audit-events', query: ['action' => 'api_key.created']);
        self::assertSame([$b->publicId], array_column($created->data()['data'], 'tenant_id'));

        $event = $this->httpAs($op, 'GET', '/v1/audit-events/' . $onlyA->data()['data'][0]['id']);
        self::assertSame(200, $event->status);
        $this->assertMatchesResponseSchema('audit_events.get', 200, $event->data());

        $badAction = $this->httpAs($op, 'GET', '/v1/audit-events', query: ['action' => 'drop table']);
        self::assertSame(422, $badAction->status);
        $this->assertMatchesResponseSchema('audit_events.list', 422, $badAction->data());
        $unknownTenant = $this->httpAs($op, 'GET', '/v1/audit-events', query: ['tenant' => 'tnt_00000000000000000000000000']);
        self::assertSame(404, $unknownTenant->status);
        $this->assertMatchesResponseSchema('audit_events.list', 404, $unknownTenant->data());
    }

    public function testThePlatformEventOfAnErasedTenantIsVisibleToOperatorsOnly(): void
    {
        $tenant = $this->tenant();
        $survivor = $this->tenant('Survivor');
        $key = $this->key($survivor, [Scope::AUDIT_READ]);
        $service = $this->services->tenantService();
        $actor = $this->operatorActor();
        $service->delete($actor, $tenant->publicId);
        $service->hardDelete($actor, $tenant->publicId, $service->previewHardDelete($actor, $tenant->publicId)['confirm_token']);

        $erased = $this->httpAs($this->operatorSession(), 'GET', '/v1/audit-events', query: ['action' => 'tenant.erased']);
        self::assertCount(1, $erased->data()['data']);
        self::assertNull($erased->data()['data'][0]['tenant_id']);
        self::assertSame([], $this->http('GET', '/v1/audit-events', $key['secret'], query: ['action' => 'tenant.erased'])->data()['data']);
    }

    /** #709: who, a family of actions, a time range, a search across record and action, and names beside ids. */
    public function testTheFiltersAndTheNames(): void
    {
        $op = $this->operatorSession();
        $acme = $this->tenant('Acme');
        $this->tick();
        $key = $this->key($acme, [Scope::AUDIT_READ], 'Reporting key');
        $this->tick();
        $other = $this->tenant('Other');
        $list = fn (array $query): array => $this->httpAs($op, 'GET', '/v1/audit-events', query: $query)->data()['data'];

        $family = $list(['action' => 'api_key']);
        self::assertSame(['api_key.created'], array_column($family, 'action'));
        $this->assertMatchesResponseSchema('audit_events.list', 200, ['data' => $family, 'next_cursor' => null]);
        self::assertSame(['Acme', 'Reporting key', $key['id']], [$family[0]['tenant_name'], $family[0]['target_name'], $family[0]['target_id']]);
        self::assertSame(['api_key.created'], array_column($list(['q' => 'api_key']), 'action'), 'the search matches the action');
        self::assertSame(['api_key.created'], array_column($list(['q' => substr($key['id'], 0, 12)]), 'action'), 'and the start of a record id');
        self::assertSame([], $list(['actor' => 'nobody-at-all']));
        self::assertCount(6, $list(['actor' => 'syst']), 'the operator\'s account, two tenants, each with its platform record, and the key');

        $created = $list(['action' => 'platform.tenant_created']);
        self::assertSame([$other->publicId, $acme->publicId], array_column($created, 'target_id'));
        self::assertSame([null, null], array_column($created, 'tenant_id'));
        self::assertSame(['Other', 'Acme'], array_column($created, 'target_name'), 'the name as it was recorded');

        // the clock started at 12:00:00; the key was made at 12:00:01, Other at 12:00:02
        $window = $list(['since' => '2026-12-03T12:00:01Z', 'until' => '2026-12-03T12:00:02Z']);
        self::assertSame(['api_key.created'], array_column($window, 'action'));
        self::assertCount(2, $list(['since' => '2026-12-03T12:00:02Z']));

        $bad = $this->httpAs($op, 'GET', '/v1/audit-events', query: ['action' => 'API key', 'since' => '2026-12-04T00:00:00Z', 'until' => '2026-12-03T00:00:00Z', 'actor' => str_repeat('a', 255)]);
        self::assertSame(422, $bad->status);
        $this->assertMatchesResponseSchema('audit_events.list', 422, $bad->data());
        self::assertSame(['/action', '/actor', '/until'], array_column($bad->data()['errors'], 'pointer'), 'every field error at once');
        self::assertSame('From must be before Until.', $bad->data()['errors'][2]['message']);
        $badTime = $this->httpAs($op, 'GET', '/v1/audit-events', query: ['since' => 'yesterday']);
        self::assertSame([422, '/since'], [$badTime->status, $badTime->data()['errors'][0]['pointer'] ?? null]);
    }

    public function testAKeyWithoutTheAuditScopeIsRefused(): void
    {
        $key = $this->key($this->tenant(), [Scope::API_KEYS_READ]);
        $refused = $this->http('GET', '/v1/audit-events', $key['secret']);
        self::assertSame([403, 'missing_scope'], [$refused->status, $refused->data()['code']]);
        $this->assertMatchesResponseSchema('audit_events.list', 403, $refused->data());
    }
}
