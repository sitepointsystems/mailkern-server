<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/** /v1/tenants/{tenant}/suppressions over HTTP, driven by a tenant's own API key: every operation against its schema, and the refusals. */
final class SuppressionsApiTest extends AppTestCase
{
    public function testAKeyManagesTheSuppressionsOfItsTenantThroughTheWholeLifecycle(): void
    {
        $tenant = $this->tenant();
        $admin = $this->key($tenant, Scope::ALL, 'Admin key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/suppressions";

        $created = $this->http('POST', $base, $admin, ['email' => 'Pat@Example.com', 'reason' => 'hard_bounced', 'note' => 'From the old provider']);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('suppressions.create', 201, $created->data());
        self::assertSame('"v1"', $created->headers['ETag']);
        $id = $created->data()['id'];
        self::assertSame(['pat@example.com', 'hard_bounced', 'manual', true], [$created->data()['email'], $created->data()['reason'], $created->data()['source'], $created->data()['active']]);
        self::assertStringStartsWith('Admin key (', $created->data()['created_by']);

        $got = $this->http('GET', "$base/$id", $admin);
        self::assertSame(200, $got->status);
        $this->assertMatchesResponseSchema('suppressions.get', 200, $got->data());

        $list = $this->http('GET', $base, $admin, query: ['q' => 'PAT@example.com']);
        self::assertSame([$id], array_column($list->data()['data'], 'id'));
        $this->assertMatchesResponseSchema('suppressions.list', 200, $list->data());
        self::assertSame([$id], array_column($this->http('GET', $base, $admin, query: ['reason' => 'hard_bounced'])->data()['data'], 'id'));
        self::assertSame([], $this->http('GET', $base, $admin, query: ['reason' => 'complained'])->data()['data']);

        $updated = $this->http('PATCH', "$base/$id", $admin, ['reason' => 'complained', 'note' => 'Complained after the bounce'], ['If-Match' => $got->headers['ETag']]);
        self::assertSame(200, $updated->status, $updated->body);
        $this->assertMatchesResponseSchema('suppressions.update', 200, $updated->data());
        self::assertSame(['complained', 2, '"v2"'], [$updated->data()['reason'], $updated->data()['version'], $updated->headers['ETag']]);

        $imported = $this->http('POST', "$base/import", $admin, ['csv' => "email,reason\nsam@example.com,unsubscribed\npat@example.com,manual\nbroken,manual\n"]);
        self::assertSame(200, $imported->status, $imported->body);
        $this->assertMatchesResponseSchema('suppressions.import', 200, $imported->data());
        self::assertSame([1, 1, 3, [[4, 'invalid_email']]], [$imported->data()['added'], $imported->data()['already_suppressed'], $imported->data()['rows'], array_map(static fn (array $s): array => [$s['line'], $s['code']], $imported->data()['skipped'])]);

        $export = $this->http('GET', "$base/export", $admin);
        self::assertSame(200, $export->status, $export->body);
        $this->assertMatchesResponseSchema('suppressions.export', 200, $export->data());
        self::assertSame(2, $export->data()['count']);
        self::assertStringContainsString("\npat@example.com,complained,manual,\"Complained after the bounce\",", $export->data()['csv']);
        self::assertStringContainsString("\nsam@example.com,unsubscribed,import,,", $export->data()['csv']);

        $deleted = $this->http('DELETE', "$base/$id", $admin);
        self::assertSame(200, $deleted->status);
        $this->assertMatchesResponseSchema('suppressions.delete', 200, $deleted->data());
        self::assertSame(false, $deleted->data()['active']);
        self::assertSame([$id], array_column($this->http('GET', $base, $admin, query: ['state' => 'deleted'])->data()['data'], 'id'));
        self::assertSame(1, $this->http('GET', "$base/export", $admin, query: ['state' => 'deleted'])->data()['count']);

        $restored = $this->http('POST', "$base/$id/restore", $admin);
        self::assertSame(200, $restored->status);
        $this->assertMatchesResponseSchema('suppressions.restore', 200, $restored->data());
        self::assertSame([null, true, 'complained'], [$restored->data()['deleted_at'], $restored->data()['active'], $restored->data()['reason']]);

        $this->http('DELETE', "$base/$id", $admin);
        $preview = $this->http('POST', "$base/$id/permanent-delete/preview", $admin);
        self::assertSame(200, $preview->status);
        $this->assertMatchesResponseSchema('suppressions.permanent_delete_preview', 200, $preview->data());
        self::assertSame(['email_address' => 1], array_column($preview->data()['will_delete'], 'count', 'type'));
        self::assertSame('pat@example.com', $preview->data()['resource']['name']);
        $gone = $this->http('DELETE', "$base/$id/permanent", $admin, headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']]);
        self::assertSame(204, $gone->status, $gone->body);
        $again = $this->http('DELETE', "$base/$id/permanent", $admin, headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']]);
        self::assertSame(404, $again->status, 'Erased: there is nothing left to erase.');
        $missing = $this->http('GET', "$base/$id", $admin);
        self::assertSame(404, $missing->status);
        $this->assertMatchesResponseSchema('suppressions.get', 404, $missing->data());
    }

    public function testRefusalsMatchTheContract(): void
    {
        $tenant = $this->tenant();
        $admin = $this->key($tenant, Scope::ALL, 'Admin key')['secret'];
        $reader = $this->key($tenant, [Scope::SUPPRESSIONS_READ], 'Reader')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/suppressions";

        self::assertSame(401, $this->http('GET', $base)->status);
        self::assertSame(401, $this->http('GET', "$base/export")->status);
        $noScope = $this->http('POST', $base, $reader, ['email' => 'pat@example.com']);
        self::assertSame([403, 'missing_scope'], [$noScope->status, $noScope->data()['code']]);
        $this->assertMatchesResponseSchema('suppressions.create', 403, $noScope->data());
        $noImport = $this->http('POST', "$base/import", $reader, ['csv' => "pat@example.com\n"]);
        self::assertSame([403, 'missing_scope'], [$noImport->status, $noImport->data()['code']]);
        self::assertSame(200, $this->http('GET', "$base/export", $reader)->status, 'Export needs only read.');

        $bad = $this->http('POST', $base, $admin, ['email' => 'pat@localhost']);
        self::assertSame([422, '/email', 'format'], [$bad->status, $bad->data()['errors'][0]['pointer'] ?? null, $bad->data()['errors'][0]['code'] ?? null], $bad->body);
        $this->assertMatchesResponseSchema('suppressions.create', 422, $bad->data());
        $source = $this->http('POST', $base, $admin, ['email' => 'pat@example.com', 'source' => 'feedback']);
        self::assertSame(422, $source->status, 'The source is not the caller\'s to set.');
        $reason = $this->http('POST', $base, $admin, ['email' => 'pat@example.com', 'reason' => 'bounced']);
        self::assertSame(422, $reason->status);
        $emptyCsv = $this->http('POST', "$base/import", $admin, ['csv' => "\n\n"]);
        self::assertSame([422, '/csv', 'empty'], [$emptyCsv->status, $emptyCsv->data()['errors'][0]['pointer'] ?? null, $emptyCsv->data()['errors'][0]['code'] ?? null]);
        $this->assertMatchesResponseSchema('suppressions.import', 422, $emptyCsv->data());
        $badState = $this->http('GET', "$base/export", $admin, query: ['state' => 'gone']);
        self::assertSame(422, $badState->status);
        $this->assertMatchesResponseSchema('suppressions.export', 422, $badState->data());
        $badReason = $this->http('GET', $base, $admin, query: ['reason' => 'bounced']);
        self::assertSame(422, $badReason->status);

        $id = $this->http('POST', $base, $admin, ['email' => 'pat@example.com'])->data()['id'];
        $taken = $this->http('POST', $base, $admin, ['email' => 'PAT@example.com']);
        self::assertSame([422, 'taken'], [$taken->status, $taken->data()['errors'][0]['code'] ?? null]);

        $noVersion = $this->http('PATCH', "$base/$id", $admin, ['note' => 'x']);
        self::assertSame(428, $noVersion->status);
        $this->assertMatchesResponseSchema('suppressions.update', 428, $noVersion->data());
        $badVersion = $this->http('PATCH', "$base/$id", $admin, ['note' => 'x'], ['If-Match' => '"v9"']);
        self::assertSame(412, $badVersion->status);
        $this->assertMatchesResponseSchema('suppressions.update', 412, $badVersion->data());
        $readOnly = $this->http('PATCH', "$base/$id", $admin, ['email' => 'sam@example.com'], ['If-Match' => '"v1"']);
        self::assertSame(422, $readOnly->status, 'The address is fixed.');

        self::assertSame(404, $this->http('GET', "$base/sup_00000000000000000000000000", $admin)->status);
        $notDeleted = $this->http('POST', "$base/$id/restore", $admin);
        self::assertSame([409, 'not_deleted'], [$notDeleted->status, $notDeleted->data()['code']]);
        $this->assertMatchesResponseSchema('suppressions.restore', 409, $notDeleted->data());
        $previewLive = $this->http('POST', "$base/$id/permanent-delete/preview", $admin);
        self::assertSame([409, 'not_deleted'], [$previewLive->status, $previewLive->data()['code']]);
        $this->assertMatchesResponseSchema('suppressions.permanent_delete_preview', 409, $previewLive->data());

        $this->http('DELETE', "$base/$id", $admin);
        $releasedEdit = $this->http('PATCH', "$base/$id", $admin, ['note' => 'x'], ['If-Match' => '"v2"']);
        self::assertSame([409, 'deleted'], [$releasedEdit->status, $releasedEdit->data()['code']]);
        $this->http('POST', $base, $admin, ['email' => 'pat@example.com', 'reason' => 'complained']);
        $conflict = $this->http('POST', "$base/$id/restore", $admin);
        self::assertSame([409, 'restore_conflict'], [$conflict->status, $conflict->data()['code']]);

        $noToken = $this->http('DELETE', "$base/$id/permanent", $admin);
        self::assertSame([428, 'confirmation_required'], [$noToken->status, $noToken->data()['code']]);
        $this->assertMatchesResponseSchema('suppressions.delete_permanently', 428, $noToken->data());
        $otherKey = $this->key($tenant, Scope::ALL, 'Other admin')['secret'];
        $preview = $this->http('POST', "$base/$id/permanent-delete/preview", $admin)->data();
        $foreignToken = $this->http('DELETE', "$base/$id/permanent", $otherKey, headers: ['Mailkern-Confirm' => $preview['confirm_token']]);
        self::assertSame([409, 'confirmation_invalid'], [$foreignToken->status, $foreignToken->data()['code']], 'A token works only for the caller who asked for the preview.');
        $this->assertMatchesResponseSchema('suppressions.delete_permanently', 409, $foreignToken->data());
        // A suppression has no children, so nothing can change between preview and erase: preview_stale
        // cannot arise here (the domains and connections contract tests cover it).

        $deletedTenant = $this->tenant('Globex');
        $globexKey = $this->key($deletedTenant, Scope::ALL)['secret'];
        $this->services->tenantService()->delete($this->operatorActor(), $deletedTenant->publicId);
        self::assertSame(401, $this->http('POST', "/v1/tenants/{$deletedTenant->publicId}/suppressions", $globexKey, ['email' => 'pat@example.com'])->status, "A deleted tenant's keys do not authenticate.");
    }
}
