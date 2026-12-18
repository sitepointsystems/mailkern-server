<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tests\Support\AppTestCase;

/** /v1/tenants over HTTP: every status the contract names, each body checked against its schema. */
final class TenantsApiTest extends AppTestCase
{
    public function testTheWholeLifecycleOverHttp(): void
    {
        $op = $this->operatorSession();

        $created = $this->httpAs($op, 'POST', '/v1/tenants', ['name' => 'Acme']);
        self::assertSame(201, $created->status, $created->body);
        self::assertSame('"v1"', $created->headers['ETag']);
        $this->assertMatchesResponseSchema('tenants.create', 201, $created->data());
        $id = $created->data()['id'];
        $path = "/v1/tenants/$id";

        $got = $this->httpAs($op, 'GET', $path);
        self::assertSame(200, $got->status);
        $this->assertMatchesResponseSchema('tenants.get', 200, $got->data());

        $list = $this->httpAs($op, 'GET', '/v1/tenants', query: ['limit' => '10']);
        self::assertSame([$id], array_column($list->data()['data'], 'id'));
        $this->assertMatchesResponseSchema('tenants.list', 200, $list->data());

        $noVersion = $this->httpAs($op, 'PATCH', $path, ['name' => 'Acme Ltd']);
        self::assertSame([428, 'version_required'], [$noVersion->status, $noVersion->data()['code']]);
        $this->assertMatchesResponseSchema('tenants.update', 428, $noVersion->data());

        $stale = $this->httpAs($op, 'PATCH', $path, ['name' => 'Acme Ltd'], ['If-Match' => '"v9"']);
        self::assertSame([412, 'version_mismatch'], [$stale->status, $stale->data()['code']]);
        $this->assertMatchesResponseSchema('tenants.update', 412, $stale->data());

        $updated = $this->httpAs($op, 'PATCH', $path, ['name' => 'Acme Ltd'], ['If-Match' => '"v1"']);
        self::assertSame(200, $updated->status, $updated->body);
        self::assertSame(['Acme Ltd', '"v2"'], [$updated->data()['name'], $updated->headers['ETag']]);

        $early = $this->httpAs($op, 'POST', "$path/permanent-delete/preview");
        self::assertSame([409, 'not_deleted'], [$early->status, $early->data()['code']]);
        $this->assertMatchesResponseSchema('tenants.permanent_delete_preview', 409, $early->data());

        $deleted = $this->httpAs($op, 'DELETE', $path);
        self::assertSame(200, $deleted->status);
        self::assertNotNull($deleted->data()['deleted_at']);
        $this->assertMatchesResponseSchema('tenants.delete', 200, $deleted->data());
        self::assertSame(200, $this->httpAs($op, 'DELETE', $path)->status, 'Soft delete is idempotent.');
        self::assertSame([], $this->httpAs($op, 'GET', '/v1/tenants')->data()['data']);
        self::assertSame([$id], array_column($this->httpAs($op, 'GET', '/v1/tenants', query: ['state' => 'deleted'])->data()['data'], 'id'));

        $restored = $this->httpAs($op, 'POST', "$path/restore");
        self::assertSame(200, $restored->status);
        self::assertNull($restored->data()['deleted_at']);
        $again = $this->httpAs($op, 'POST', "$path/restore");
        self::assertSame([409, 'not_deleted'], [$again->status, $again->data()['code']]);
        $this->assertMatchesResponseSchema('tenants.restore', 409, $again->data());

        $this->httpAs($op, 'DELETE', $path);
        $preview = $this->httpAs($op, 'POST', "$path/permanent-delete/preview");
        self::assertSame(200, $preview->status);
        $this->assertMatchesResponseSchema('tenants.permanent_delete_preview', 200, $preview->data());

        $unconfirmed = $this->httpAs($op, 'DELETE', "$path/permanent");
        self::assertSame([428, 'confirmation_required'], [$unconfirmed->status, $unconfirmed->data()['code']]);
        $this->assertMatchesResponseSchema('tenants.delete_permanently', 428, $unconfirmed->data());
        $wrong = $this->httpAs($op, 'DELETE', "$path/permanent", headers: ['Mailkern-Confirm' => 'nope']);
        self::assertSame([409, 'confirmation_invalid'], [$wrong->status, $wrong->data()['code']]);

        $gone = $this->httpAs($op, 'DELETE', "$path/permanent", headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']]);
        self::assertSame(204, $gone->status);
        self::assertSame('', $gone->body);
        $missing = $this->httpAs($op, 'GET', $path);
        self::assertSame([404, 'not_found'], [$missing->status, $missing->data()['code']]);
        $this->assertMatchesResponseSchema('tenants.get', 404, $missing->data());
    }

    public function testValidationErrorsNameEveryField(): void
    {
        $op = $this->operatorSession();
        $bad = $this->httpAs($op, 'POST', '/v1/tenants', ['name' => '', 'status' => 'closed', 'plan' => 'x']);
        self::assertSame(422, $bad->status);
        self::assertSame('application/problem+json', $bad->headers['Content-Type']);
        $this->assertMatchesResponseSchema('tenants.create', 422, $bad->data());
        $pointers = array_column($bad->data()['errors'], 'pointer');
        foreach (['/name', '/status', '/plan'] as $pointer) {
            self::assertContains($pointer, $pointers);
        }
        $badList = $this->httpAs($op, 'GET', '/v1/tenants', query: ['state' => 'gone', 'limit' => '0']);
        self::assertSame(422, $badList->status);
        $this->assertMatchesResponseSchema('tenants.list', 422, $badList->data());
    }

    public function testMalformedRequestsAreRefusedBeforeTheOperation(): void
    {
        $op = $this->operatorSession();
        self::assertSame(400, $this->httpAs($op, 'POST', '/v1/tenants', '{"name":', ['Content-Type' => 'application/json'])->status);
        self::assertSame(415, $this->httpAs($op, 'POST', '/v1/tenants', 'name=Acme', ['Content-Type' => 'application/x-www-form-urlencoded'])->status);
        $empty = $this->httpAs($op, 'POST', '/v1/tenants');
        self::assertSame([422, 'body_required'], [$empty->status, $empty->data()['errors'][0]['code']]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenants'));
    }

    public function testCallersWhoAreNotOperatorsAreRefused(): void
    {
        $tenant = $this->tenant();
        $key = $this->key($tenant);
        $person = $this->signIn($this->plainUser());

        $anonymous = $this->http('GET', '/v1/tenants');
        self::assertSame([401, 'unauthenticated'], [$anonymous->status, $anonymous->data()['code']]);
        $this->assertMatchesResponseSchema('tenants.list', 401, $anonymous->data());
        self::assertSame(401, $this->http('GET', '/v1/tenants', 'mk_' . str_repeat('a', 48))->status);
        self::assertSame(401, $this->http('GET', '/v1/tenants', headers: ['Authorization' => 'Basic abc'])->status);

        foreach ([$this->http('GET', '/v1/tenants', $key['secret']), $this->httpAs($person, 'GET', '/v1/tenants')] as $refused) {
            self::assertSame([403, 'operator_required'], [$refused->status, $refused->data()['code']]);
            $this->assertMatchesResponseSchema('tenants.list', 403, $refused->data());
        }
    }

    public function testCookieCallsNeedTheCsrfHeaderForUnsafeMethods(): void
    {
        $op = $this->operatorSession();
        $forged = $this->httpAs(['token' => $op['token'], 'csrf' => 'forged'], 'POST', '/v1/tenants', ['name' => 'Forged']);
        self::assertSame([403, 'csrf_failed'], [$forged->status, $forged->data()['code']]);
        self::assertSame(200, $this->httpAs(['token' => $op['token'], 'csrf' => 'forged'], 'GET', '/v1/tenants')->status, 'Safe methods need no CSRF token.');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenants'));
    }

    public function testABlockedPermanentDeleteIsRefusedWithWhatBlocksIt(): void
    {
        $op = $this->operatorSession();
        $tenant = $this->tenant();
        $path = "/v1/tenants/{$tenant->publicId}";
        $this->httpAs($op, 'DELETE', $path);
        $token = $this->httpAs($op, 'POST', "$path/permanent-delete/preview")->data()['confirm_token'];
        $this->tenantJob($tenant, 'running');
        $preview = $this->httpAs($op, 'POST', "$path/permanent-delete/preview");
        self::assertNull($preview->data()['confirm_token']);
        $this->assertMatchesResponseSchema('tenants.permanent_delete_preview', 200, $preview->data());
        $blocked = $this->httpAs($op, 'DELETE', "$path/permanent", headers: ['Mailkern-Confirm' => $token]);
        self::assertSame([409, 'blocked'], [$blocked->status, $blocked->data()['code']]);
        $this->assertMatchesResponseSchema('tenants.delete_permanently', 409, $blocked->data());
    }
}
