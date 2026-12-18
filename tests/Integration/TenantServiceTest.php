<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Db\ListQuery;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/** Tenants: CRUD, the list contract and the delete rules of docs/PLAN.md section 5. */
final class TenantServiceTest extends AppTestCase
{
    public function testCreateRecordsTheActorTheDefaultsAndAnAuditEvent(): void
    {
        $operator = $this->operatorActor();
        $tenant = $this->services->tenantService()->create($operator, ['name' => 'Acme']);
        self::assertMatchesRegularExpression('/^tnt_[0-9A-HJKMNP-TV-Z]{26}$/', $tenant->publicId);
        self::assertSame(['Acme', 'active', 1, $operator->label], [$tenant->name, $tenant->status, $tenant->version, $tenant->createdByLabel]);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'tenant.created' AND tenant_id = ? AND actor_id = ?", [$tenant->id, $operator->id]));
    }

    public function testOnlyOperatorsManageTenants(): void
    {
        $tenant = $this->tenant();
        $person = $this->actorFor($this->plainUser());
        $key = $this->key($tenant)['actor'];
        foreach ([$person, $key] as $actor) {
            $this->assertRefused(fn () => $this->services->tenantService()->create($actor, ['name' => 'Other']), 403, 'operator_required');
            $this->assertRefused(fn () => $this->services->tenantService()->get($actor, $tenant->publicId), 403, 'operator_required');
            $this->assertRefused(fn () => $this->services->tenantService()->delete($actor, $tenant->publicId), 403, 'operator_required');
        }
    }

    public function testUpdateNeedsTheCurrentVersionAndBumpsIt(): void
    {
        $op = $this->operatorActor();
        $tenant = $this->tenant();
        $service = $this->services->tenantService();
        $this->assertRefused(fn () => $service->update($op, $tenant->publicId, null, ['name' => 'New']), 428, 'version_required');
        $this->assertRefused(fn () => $service->update($op, $tenant->publicId, 7, ['name' => 'New']), 412, 'version_mismatch');
        $updated = $service->update($op, $tenant->publicId, 1, ['name' => 'New', 'status' => 'suspended']);
        self::assertSame(['New', 'suspended', 2], [$updated->name, $updated->status, $updated->version]);
        $this->assertRefused(fn () => $service->update($op, $tenant->publicId, 1, ['name' => 'Again']), 412, 'version_mismatch');
    }

    public function testTheListIsNewestFirstWithStatesSearchAndCursor(): void
    {
        $op = $this->operatorActor();
        $service = $this->services->tenantService();
        $names = [];
        foreach (['Alpha', 'Bravo', 'Charlie', 'Delta'] as $name) {
            $this->tick();
            $names[$name] = $this->tenant($name)->publicId;
        }
        $service->delete($op, $names['Bravo']);

        $first = $service->list($op, new ListQuery(limit: 2));
        self::assertSame(['Delta', 'Charlie'], array_map(static fn ($t) => $t->name, $first->items));
        self::assertSame($names['Charlie'], $first->nextCursor);
        $second = $service->list($op, new ListQuery(limit: 2, cursor: $first->nextCursor));
        self::assertSame(['Alpha'], array_map(static fn ($t) => $t->name, $second->items));
        self::assertNull($second->nextCursor);

        self::assertSame(['Bravo'], array_map(static fn ($t) => $t->name, $service->list($op, new ListQuery('deleted'))->items));
        self::assertCount(4, $service->list($op, new ListQuery('all'))->items);
        self::assertSame(['Charlie'], array_map(static fn ($t) => $t->name, $service->list($op, new ListQuery(search: 'arl'))->items));
        self::assertSame(['Delta'], array_map(static fn ($t) => $t->name, $service->list($op, new ListQuery(search: $names['Delta']))->items));
        self::assertSame([], $service->list($op, new ListQuery(search: '%'))->items, 'LIKE wildcards are matched literally.');
    }

    public function testSoftDeleteStopsTheTenantsKeysAndRestoreBringsThemBack(): void
    {
        $op = $this->operatorActor();
        $tenant = $this->tenant();
        $key = $this->key($tenant, [Scope::API_KEYS_READ]);
        $service = $this->services->tenantService();

        $deleted = $service->delete($op, $tenant->publicId);
        self::assertNotNull($deleted->deletedAt);
        self::assertSame($op->label, $deleted->deletedByLabel);
        self::assertSame(2, $deleted->version);
        self::assertSame($deleted->deletedAt, $service->delete($op, $tenant->publicId)->deletedAt, 'A second delete changes nothing.');
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM api_keys WHERE tenant_id = ? AND deleted_at IS NULL', [$tenant->id]), 'Soft delete leaves the keys as they are.');
        $this->assertRefused(fn () => $this->services->apiKeyAuthenticator()->authenticate($key['secret'], null), 401, 'unauthenticated');
        $this->assertRefused(fn () => $service->update($op, $tenant->publicId, 2, ['name' => 'x']), 409, 'deleted');

        $restored = $service->restore($op, $tenant->publicId);
        self::assertNull($restored->deletedAt);
        self::assertNull($restored->deletedByLabel);
        self::assertSame($key['id'], $this->services->apiKeyAuthenticator()->authenticate($key['secret'], null)->publicId);
        $this->assertRefused(fn () => $service->restore($op, $tenant->publicId), 409, 'not_deleted');
    }

    public function testThePermanentDeletePreviewNamesEveryRelation(): void
    {
        $op = $this->operatorActor();
        $tenant = $this->tenant();
        $this->key($tenant);
        $this->key($tenant, name: 'Second');
        $this->tenantJob($tenant, 'queued');
        $this->tenantJob($tenant, 'dead');
        $this->member($tenant, 'owner');
        $this->services->sesConnectionService()->create($op, $tenant->publicId, ['region' => 'eu-west-1']);
        $service = $this->services->tenantService();

        $this->assertRefused(fn () => $service->previewHardDelete($op, $tenant->publicId), 409, 'not_deleted');
        $service->delete($op, $tenant->publicId);
        $preview = $service->previewHardDelete($op, $tenant->publicId);

        self::assertSame(['type' => 'tenant', 'id' => $tenant->publicId, 'name' => 'Acme'], $preview['resource']);
        $counts = array_column($preview['will_delete'], 'count', 'type');
        self::assertSame(['api_key' => 2, 'membership' => 1, 'profile_picture' => 0, 'ses_connection' => 1, 'ses_quota_sample' => 0, 'sending_domain' => 0, 'dns_record' => 0, 'mail_domain' => 0, 'mailbox' => 0, 'suppression' => 0, 'message' => 0, 'message_body' => 0, 'delivery_attempt' => 0, 'delivery_event' => 0, 'raw_event' => 0, 'webhook_endpoint' => 0, 'webhook_delivery' => 0, 'outbox_event' => 0, 'notice' => 0, 'usage_day' => 0, 'mail_trace_event' => 0, 'audit_event' => 6, 'job' => 2], $counts);
        self::assertSame([], $preview['blocked_by']);
        self::assertIsString($preview['confirm_token']);
    }

    public function testPermanentDeleteCascadesKeysAuditAndIdleJobsAndLeavesAPlatformEvent(): void
    {
        $op = $this->operatorActor();
        $tenant = $this->tenant();
        $other = $this->tenant('Other');
        $this->key($tenant);
        $person = $this->member($tenant);
        $this->member($other);
        $this->key($other);
        $this->tenantJob($tenant, 'queued');
        $this->tenantJob($tenant, 'completed');
        $jobId = (int) $this->db->value('SELECT id FROM jobs WHERE tenant_id = ? LIMIT 1', [$tenant->id]);
        $this->db->insert('job_attempts', ['job_id' => $jobId, 'attempt' => 1, 'worker' => 'w', 'status' => 'failed', 'started_at' => $this->db->now()]);
        $this->db->insert('dead_letters', ['job_id' => $jobId, 'type' => 'test.job', 'payload' => '{}', 'created_at' => $this->db->now()]);
        $this->tenantJob($other, 'queued');
        $service = $this->services->tenantService();
        $service->delete($op, $tenant->publicId);
        $token = $service->previewHardDelete($op, $tenant->publicId)['confirm_token'];

        $this->assertRefused(fn () => $service->hardDelete($op, $tenant->publicId, null), 428, 'confirmation_required');
        $service->hardDelete($op, $tenant->publicId, $token);

        self::assertNull($this->db->value('SELECT id FROM tenants WHERE id = ?', [$tenant->id]));
        foreach (['api_keys', 'memberships', 'audit_events', 'jobs'] as $table) {
            self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM `$table` WHERE tenant_id = ?", [$tenant->id]), $table);
            self::assertGreaterThan(0, (int) $this->db->value("SELECT COUNT(*) FROM `$table` WHERE tenant_id = ?", [$other->id]), "The $table of another tenant stay.");
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM job_attempts WHERE job_id = ?', [$jobId]));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM dead_letters WHERE job_id = ?', [$jobId]));
        self::assertNotNull($this->db->value('SELECT id FROM users WHERE id = ? AND deleted_at IS NULL', [$person->id]), 'The member keeps their account.');
        $erased = $this->db->row("SELECT * FROM audit_events WHERE action = 'tenant.erased'");
        self::assertNotNull($erased);
        self::assertNull($erased['tenant_id']);
        self::assertSame($tenant->publicId, $erased['target_public_id']);
        $this->assertRefused(fn () => $service->get($op, $tenant->publicId), 404, 'not_found');
        $this->assertRefused(fn () => $service->hardDelete($op, $tenant->publicId, $token), 404, 'not_found');
    }

    public function testARunningJobBlocksThePermanentDelete(): void
    {
        $op = $this->operatorActor();
        $tenant = $this->tenant();
        $service = $this->services->tenantService();
        $service->delete($op, $tenant->publicId);
        $token = $service->previewHardDelete($op, $tenant->publicId)['confirm_token'];
        $this->tenantJob($tenant, 'running');

        $preview = $service->previewHardDelete($op, $tenant->publicId);
        self::assertSame('job', $preview['blocked_by'][0]['type']);
        self::assertSame(1, $preview['blocked_by'][0]['count']);
        self::assertNull($preview['confirm_token']);
        $refusal = $this->assertRefused(fn () => $service->hardDelete($op, $tenant->publicId, $token), 409, 'blocked');
        self::assertSame('job', $refusal->extra['blocked_by'][0]['type']);
        self::assertNotNull($this->db->value('SELECT id FROM tenants WHERE id = ?', [$tenant->id]));
    }

    public function testATokenFromAStalePreviewIsRefused(): void
    {
        $op = $this->operatorActor();
        $tenant = $this->tenant();
        $service = $this->services->tenantService();
        $service->delete($op, $tenant->publicId);
        $token = $service->previewHardDelete($op, $tenant->publicId)['confirm_token'];
        $this->tenantJob($tenant, 'queued');
        $refusal = $this->assertRefused(fn () => $service->hardDelete($op, $tenant->publicId, $token), 409, 'preview_stale');
        self::assertSame(1, array_column($refusal->extra['preview']['will_delete'], 'count', 'type')['job']);
        self::assertNotNull($this->db->value('SELECT id FROM tenants WHERE id = ?', [$tenant->id]));
    }

    public function testTheDatabaseItselfRefusesToEraseATenantThatStillHasJobs(): void
    {
        $tenant = $this->tenant();
        $this->tenantJob($tenant, 'running');
        $this->expectException(\PDOException::class);
        $this->db->execute('DELETE FROM tenants WHERE id = ?', [$tenant->id]);
    }
}
