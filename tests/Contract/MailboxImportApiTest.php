<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Jobs\Tasks\MailboxImportSignInTask;
use Mailkern\MailServer\Import\MailImportGrant;
use Mailkern\MailServer\Import\MailImportRefused;
use Mailkern\MailServer\Import\MailImportSignIn;
use Mailkern\MailServer\Import\MailImportSources;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeMailImportSource;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Imports of mail into a mailbox (M8.5 slice I1, #470): the resource mailbox_imports.* over HTTP and MCP, for owners
 * only, its states, its audit events, and the sealed slot for the sign-in handle and the refresh token, which never
 * come out of the API, the audit or the task's summary. The source is a fake (no Graph client in this slice).
 */
final class MailboxImportApiTest extends AppTestCase
{
    private const string MAILBOX_PASSWORD = 'mailkern-first-password';
    private const string TOKEN = 'refresh-0.AAAA-example-token-value-never-shown';

    private FakeMailImportSource $source;

    protected function setUp(): void
    {
        parent::setUp();
        $this->source = new FakeMailImportSource($this->clock);
        $this->services->useMailImportSources(FakeMailImportSource::sources($this->source));
    }

    public function testOnlyOwnersAndNamedKeys(): void
    {
        foreach ([Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE] as $scope) {
            self::assertContains($scope, Scope::ALL);
            self::assertContains($scope, Role::scopes(Role::OWNER));
            self::assertNotContains($scope, Role::scopes(Role::MEMBER));
            self::assertNotContains($scope, Role::scopes(Role::VIEWER));
            self::assertNotContains($scope, Scope::DEFAULT);
            self::assertArrayHasKey($scope, Scope::LABELS);
        }

        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports";
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role));
            self::assertSame([403, 'missing_scope'], $this->answer($this->httpAs($session, 'GET', $base)), $role);
            self::assertSame([403, 'missing_scope'], $this->answer($this->httpAs($session, 'POST', $base, ['source' => 'microsoft_365'])), $role);
        }
        // every mailbox scope but not the imports'; the reading scope alone cannot start one; another tenant's key
        $mailboxes = $this->key($tenant, [Scope::MAILBOXES_READ, Scope::MAILBOXES_WRITE, Scope::MAILBOXES_DELETE], 'Mailbox key')['secret'];
        self::assertSame([403, 'missing_scope'], $this->answer($this->http('GET', $base, $mailboxes)));
        $reader = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ], 'Import reader')['secret'];
        self::assertSame(200, $this->http('GET', $base, $reader)->status);
        self::assertSame([403, 'missing_scope'], $this->answer($this->http('POST', $base, $reader, ['source' => 'microsoft_365'])));
        $other = $this->key($this->tenant('Other Co'), [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Theirs')['secret'];
        self::assertSame(404, $this->http('POST', $base, $other, ['source' => 'microsoft_365'])->status);
        self::assertSame([], $this->source->handles, 'no refused call started a sign-in');

        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@mail-co.example'));
        self::assertSame(201, $this->httpAs($owner, 'POST', $base, ['source' => 'microsoft_365'])->status);
        self::assertSame(200, $this->httpAs($owner, 'GET', $base)->status);
    }

    public function testTheLifecycleAndTheSealedToken(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports";
        $bodies = [];

        $created = $this->http('POST', $base, $secret, ['source' => 'microsoft_365']);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('mailbox_imports.create', 201, $created->data());
        $bodies[] = $created->body;
        $import = $created->data();
        $id = $import['id'];
        self::assertSame(['mailbox_import', $mailbox, 'microsoft_365', 'waiting_for_sign_in', null, false, null], [$import['object'], $import['mailbox_id'], $import['source'], $import['state'], $import['state_reason'], $import['token_held'], $import['source_account']]);
        self::assertSame(['user_code' => 'FAKE-0001', 'verification_uri' => FakeMailImportSource::URI, 'expires_at' => '2026-12-03T12:15:00.000Z'], $import['sign_in']);
        self::assertSame(['folders_total' => 0, 'folders_done' => 0, 'messages' => 0, 'archive_messages' => 0, 'bytes' => 0, 'errors' => 0, 'contacts' => null, 'calendar' => null, 'notes' => null], $import['progress']);
        self::assertFalse($import['include_archive']);
        self::assertSame(['mail'], $import['brings']);
        self::assertSame('"v1"', $created->headers['ETag'] ?? null);
        // the handle is sealed: not in the row in clear, and it opens only as this import's
        $row = $this->db->row('SELECT sign_in_handle_sealed, refresh_token_sealed FROM mailbox_imports WHERE public_id = ?', [$id]);
        self::assertStringStartsWith('v1.', (string) $row['sign_in_handle_sealed']);
        self::assertStringNotContainsString($this->source->handles['FAKE-0001'], (string) $row['sign_in_handle_sealed']);
        self::assertNull($row['refresh_token_sealed']);

        // one import at a time a mailbox
        $again = $this->http('POST', $base, $secret, ['source' => 'microsoft_365']);
        self::assertSame([409, 'import_running'], $this->answer($again));
        self::assertSame($id, $again->data()['import_id'] ?? null);
        // nothing to pause yet
        self::assertSame([409, 'not_pausable'], $this->answer($this->http('POST', "$base/$id/pause", $secret)));

        // not yet approved: still waiting, and the source was asked with the handle it gave
        $this->clock->advance('PT5S');
        self::assertSame(['signed_in' => 0, 'failed' => 0, 'waiting' => 1], $this->services->mailboxImportService()->checkSignIns());
        self::assertSame(['FAKE-0001'], $this->source->polled);
        // a source that cannot be reached is asked again at the next run
        $this->source->unreachable('FAKE-0001');
        self::assertSame(['signed_in' => 0, 'failed' => 0, 'waiting' => 1], $this->services->mailboxImportService()->checkSignIns());

        $this->source->approve('FAKE-0001', self::TOKEN, 'person@source.example');
        $summary = (new MailboxImportSignInTask($this->services->mailboxImportService()))->run($this->clock->now());
        self::assertSame('signed in 1, failed 0, waiting 0', $summary);
        $got = $this->http('GET', "$base/$id", $secret);
        $this->assertMatchesResponseSchema('mailbox_imports.get', 200, $got->data());
        $bodies[] = $got->body;
        $import = $got->data();
        self::assertSame(['queued', null, true, 'person@source.example', 2], [$import['state'], $import['sign_in'], $import['token_held'], $import['source_account'], $import['version']]);
        self::assertSame('2026-12-03T12:00:05.000Z', $import['signed_in_at']);
        // the token is sealed to this import: it opens as its own, not in clear, the handle gone
        $row = $this->db->row('SELECT id, sign_in_handle_sealed, refresh_token_sealed, sign_in_user_code FROM mailbox_imports WHERE public_id = ?', [$id]);
        self::assertNull($row['sign_in_handle_sealed']);
        self::assertNull($row['sign_in_user_code']);
        self::assertStringNotContainsString(self::TOKEN, (string) $row['refresh_token_sealed']);
        $record = $this->services->mailboxImportService()->get($this->operatorActor(), $tenant->publicId, $mailbox, $id);
        self::assertSame(self::TOKEN, $this->services->mailboxImportService()->refreshToken($record));

        // pause and resume; pausing twice changes nothing
        $paused = $this->http('POST', "$base/$id/pause", $secret);
        $this->assertMatchesResponseSchema('mailbox_imports.pause', 200, $paused->data());
        self::assertSame(['paused', 'by_person', 3, true], [$paused->data()['state'], $paused->data()['state_reason'], $paused->data()['version'], $paused->data()['token_held']]);
        self::assertSame(3, $this->http('POST', "$base/$id/pause", $secret)->data()['version']);
        $resumed = $this->http('POST', "$base/$id/resume", $secret);
        self::assertSame(['queued', null, 4], [$resumed->data()['state'], $resumed->data()['state_reason'], $resumed->data()['version']]);
        self::assertSame([409, 'not_paused'], $this->answer($this->http('POST', "$base/$id/resume", $secret)));
        // the engine (slice I2) runs it; a running one pauses too
        $this->db->execute("UPDATE mailbox_imports SET state = 'running' WHERE public_id = ?", [$id]);
        self::assertSame('paused', $this->http('POST', "$base/$id/pause", $secret)->data()['state']);
        // the engine's quota pause is resumed like a person's
        $this->db->execute("UPDATE mailbox_imports SET state_reason = 'quota_full' WHERE public_id = ?", [$id]);
        self::assertSame('queued', $this->http('POST', "$base/$id/resume", $secret)->data()['state']);

        // cancel: the token goes at once; cancelling twice is no error; it cannot be paused or resumed after
        $cancelled = $this->http('POST', "$base/$id/cancel", $secret);
        $this->assertMatchesResponseSchema('mailbox_imports.cancel', 200, $cancelled->data());
        $bodies[] = $cancelled->body;
        self::assertSame(['cancelled', 'by_person', false], [$cancelled->data()['state'], $cancelled->data()['state_reason'], $cancelled->data()['token_held']]);
        self::assertNotNull($cancelled->data()['ended_at']);
        self::assertSame(['refresh_token_sealed' => null, 'token_sealed_at' => null, 'sign_in_handle_sealed' => null], $this->db->row('SELECT refresh_token_sealed, token_sealed_at, sign_in_handle_sealed FROM mailbox_imports WHERE public_id = ?', [$id]));
        self::assertNull($this->services->mailboxImportService()->refreshToken($record));
        self::assertSame(200, $this->http('POST', "$base/$id/cancel", $secret)->status);
        self::assertSame([409, 'not_pausable'], $this->answer($this->http('POST', "$base/$id/pause", $secret)));
        self::assertSame([409, 'not_paused'], $this->answer($this->http('POST', "$base/$id/resume", $secret)));

        // a new import may start now; the list is newest first, with a cursor
        $this->tick();
        $second = $this->http('POST', $base, $secret, ['source' => 'microsoft_365']);
        self::assertSame([201, 'FAKE-0002'], [$second->status, $second->data()['sign_in']['user_code'] ?? null]);
        $list = $this->http('GET', $base, $secret, query: ['limit' => '1']);
        $this->assertMatchesResponseSchema('mailbox_imports.list', 200, $list->data());
        self::assertSame([$second->data()['id']], array_column($list->data()['data'], 'id'));
        $rest = $this->http('GET', $base, $secret, query: ['cursor' => $list->data()['next_cursor']]);
        self::assertSame([[$id], null], [array_column($rest->data()['data'], 'id'), $rest->data()['next_cursor']]);
        $bodies[] = $list->body . $rest->body;
        self::assertSame([422, 422], [$this->http('GET', $base, $secret, query: ['limit' => '0'])->status, $this->http('GET', $base, $secret, query: ['cursor' => 'nope'])->status]);
        // a finished import has ended: cancelling it is refused
        $this->db->execute("UPDATE mailbox_imports SET state = 'finished' WHERE public_id = ?", [$second->data()['id']]);
        self::assertSame([409, 'ended'], $this->answer($this->http('POST', "$base/{$second->data()['id']}/cancel", $secret)));

        // the audit names the import, its source and account, never the token, handle or code
        $audit = $this->db->rows("SELECT action, actor_type, detail FROM audit_events WHERE action LIKE 'mailbox.import%' ORDER BY id");
        self::assertSame(['mailbox.import_created', 'mailbox.import_signed_in', 'mailbox.import_paused', 'mailbox.import_resumed', 'mailbox.import_paused', 'mailbox.import_resumed', 'mailbox.import_cancelled', 'mailbox.import_created'], array_column($audit, 'action'));
        self::assertSame('system', $audit[1]['actor_type']);
        self::assertSame(['import' => $id, 'source' => 'microsoft_365', 'account' => 'person@source.example'], json_decode((string) $audit[1]['detail'], true));
        self::assertSame(['import' => $id, 'from' => 'running'], json_decode((string) $audit[4]['detail'], true));
        self::assertSame(['import' => $id, 'was' => 'quota_full'], json_decode((string) $audit[5]['detail'], true));
        foreach ([...array_column($audit, 'detail'), ...$bodies, $summary] as $text) {
            self::assertStringNotContainsString(self::TOKEN, (string) $text);
            self::assertStringNotContainsString($this->source->handles['FAKE-0001'], (string) $text);
            self::assertStringNotContainsString('sealed', (string) $text);
        }
        self::assertStringNotContainsString('FAKE-000', implode("\n", array_column($audit, 'detail')));
    }

    public function testSignInsThatEndTheImport(): void
    {
        $tenant = $this->tenant('Mail Co');
        $service = $this->services->mailboxImportService();
        $owner = $this->operatorActor();
        $one = $this->mailbox($tenant, 'one@mail.example.com');
        $two = $this->mailbox($tenant, 'two@mail.example.com');
        $three = $this->mailbox($tenant, 'three@mail.example.com');
        $declined = $service->create($owner, $tenant->publicId, $one, ['source' => 'microsoft_365']);
        $expired = $service->create($owner, $tenant->publicId, $two, ['source' => 'microsoft_365']);
        $moved = $service->create($owner, $tenant->publicId, $three, ['source' => 'microsoft_365']);
        $this->source->decline('FAKE-0001');
        // a sealed handle copied onto another import's row does not open there
        $this->db->execute('UPDATE mailbox_imports SET sign_in_handle_sealed = (SELECT s FROM (SELECT sign_in_handle_sealed AS s FROM mailbox_imports WHERE public_id = ?) AS x) WHERE public_id = ?', [$expired->publicId, $moved->publicId]);
        self::assertSame(['signed_in' => 0, 'failed' => 2, 'waiting' => 1], $service->checkSignIns());
        self::assertSame(['FAKE-0001', 'FAKE-0002'], $this->source->polled, 'the copied handle was never sent');
        self::assertSame(['failed', 'sign_in_declined'], [$service->get($owner, $tenant->publicId, $one, $declined->publicId)->state, $service->get($owner, $tenant->publicId, $one, $declined->publicId)->stateReason]);
        self::assertSame('sign_in_refused', $service->get($owner, $tenant->publicId, $three, $moved->publicId)->stateReason);

        // the code runs out: failed without asking the source
        $this->clock->advance('PT901S');
        self::assertSame(['signed_in' => 0, 'failed' => 1, 'waiting' => 0], $service->checkSignIns());
        self::assertSame(['FAKE-0001', 'FAKE-0002'], $this->source->polled);
        $ended = $service->get($owner, $tenant->publicId, $two, $expired->publicId);
        self::assertSame(['failed', 'sign_in_expired', false, null], [$ended->state, $ended->stateReason, $ended->tokenHeld, $ended->toApi()['sign_in']]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_imports WHERE sign_in_handle_sealed IS NOT NULL OR sign_in_user_code IS NOT NULL'));
        self::assertSame(3, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.import_failed' AND actor_type = 'system'"));

        // approved after it was cancelled: the grant is not kept
        $this->tick();
        $late = $service->create($owner, $tenant->publicId, $one, ['source' => 'microsoft_365']);
        $service->cancel($owner, $tenant->publicId, $one, $late->publicId);
        $this->source->approve('FAKE-0004', self::TOKEN, null);
        self::assertSame(['signed_in' => 0, 'failed' => 0, 'waiting' => 0], $service->checkSignIns());
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_imports WHERE refresh_token_sealed IS NOT NULL'));
    }

    public function testWhatCannotBeImported(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports";

        self::assertSame(422, $this->http('POST', $base, $secret, ['source' => 'pst_file'])->status);
        self::assertSame(422, $this->http('POST', $base, $secret, ['source' => 'microsoft_365', 'password' => 'x'])->status);
        self::assertSame(422, $this->http('POST', $base, $secret, [])->status);
        // a shared mailbox, another tenant's mailbox, an import that is not one: not found
        $shared = $this->services->sharedMailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'team@mail.example.com'])->publicId;
        self::assertSame(404, $this->http('POST', "/v1/tenants/{$tenant->publicId}/mailboxes/$shared/imports", $secret, ['source' => 'microsoft_365'])->status);
        $theirs = $this->mailbox($this->tenant('Other Co'), 'one@other.example.com', 'other.example.com');
        self::assertSame(404, $this->http('POST', "/v1/tenants/{$tenant->publicId}/mailboxes/$theirs/imports", $secret, ['source' => 'microsoft_365'])->status);
        self::assertSame(404, $this->http('GET', "$base/mim_00000000000000000000000000", $secret)->status);

        // the source will not start a sign-in
        $this->source->refuseToBegin = new MailImportRefused('sign_in_refused', 'The app is not registered.');
        self::assertSame([503, 'source_refused'], $this->answer($this->http('POST', $base, $secret, ['source' => 'microsoft_365'])));
        // no source on this installation (as in production until slice I3)
        $this->services->useMailImportSources(new MailImportSources());
        self::assertSame([503, 'source_unavailable'], $this->answer($this->http('POST', $base, $secret, ['source' => 'microsoft_365'])));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_imports'));
        self::assertNull($this->services->mailImportSources()->get('microsoft_365'));
        self::assertNull((new \Mailkern\Kernel\Services(\Mailkern\Kernel\Config::fromEnvironment(), $this->clock))->mailImportSources()->get(MailImportSources::MICROSOFT_365), 'none in production yet');

        // a deleted mailbox takes none
        $this->services->useMailImportSources(FakeMailImportSource::sources($this->source));
        $this->source->refuseToBegin = null;
        $this->services->mailboxService()->delete($this->operatorActor(), $tenant->publicId, $mailbox);
        self::assertSame([409, 'deleted'], $this->answer($this->http('POST', $base, $secret, ['source' => 'microsoft_365'])));
    }

    public function testDeletingTheMailboxEndsItsImport(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $service = $this->services->mailboxImportService();
        $import = $service->create($this->operatorActor(), $tenant->publicId, $mailbox, ['source' => 'microsoft_365']);
        $this->source->approve('FAKE-0001', self::TOKEN, 'person@source.example');
        $service->checkSignIns();
        $secret = $this->key($tenant, [Scope::MAILBOXES_DELETE, Scope::MAILBOX_IMPORTS_WRITE], 'Delete key')['secret'];

        self::assertSame(200, $this->http('DELETE', "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox", $secret)->status);
        $ended = $this->db->row('SELECT state, state_reason, refresh_token_sealed, ended_at FROM mailbox_imports WHERE public_id = ?', [$import->publicId]);
        self::assertSame(['cancelled', 'mailbox_deleted', null], [$ended['state'], $ended['state_reason'], $ended['refresh_token_sealed']]);
        self::assertNotNull($ended['ended_at']);
        self::assertSame(['import' => $import->publicId, 'reason' => 'mailbox_deleted'], json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mailbox.import_cancelled'"), true));
        // an ended import is not resumed; restoring the mailbox does not bring it back
        self::assertSame([409, 'not_paused'], $this->answer($this->http('POST', "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports/{$import->publicId}/resume", $secret)));
        $this->services->mailboxService()->restore($this->operatorActor(), $tenant->publicId, $mailbox);
        self::assertSame('cancelled', $this->db->value('SELECT state FROM mailbox_imports WHERE public_id = ?', [$import->publicId]));
        $this->services->mailboxService()->delete($this->operatorActor(), $tenant->publicId, $mailbox);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.import_cancelled'"), 'an ended import is not cancelled again');

        // erasing the mailbox erases its imports' records, and says so first
        $operator = $this->operatorActor();
        $plan = $this->services->mailboxService()->previewHardDelete($operator, $tenant->publicId, $mailbox);
        self::assertSame(1, array_column($plan['will_delete'], 'count', 'type')['mailbox_import'] ?? null);
        $this->services->mailboxService()->hardDelete($operator, $tenant->publicId, $mailbox, $plan['confirm_token']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_imports'));
    }

    public function testTheToolsOverMcp(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $actor = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['actor'];
        $call = function (string $name, array $arguments) use ($actor): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $actor);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $names = array_column(json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list'], $actor), JSON_THROW_ON_ERROR), true)['result']['tools'], 'name');
        foreach (['list', 'create', 'get', 'pause', 'resume', 'cancel'] as $verb) {
            self::assertContains("mailbox_imports_$verb", $names);
        }
        $at = ['tenant' => $tenant->publicId, 'mailbox' => $mailbox];
        $created = $call('mailbox_imports_create', $at + ['source' => 'microsoft_365']);
        self::assertFalse($created['isError'] ?? false, json_encode($created));
        self::assertSame('FAKE-0001', $created['structuredContent']['sign_in']['user_code'] ?? null);
        $id = $created['structuredContent']['id'];
        $this->source->approve('FAKE-0001', self::TOKEN, null);
        $this->services->mailboxImportService()->checkSignIns();
        self::assertSame('queued', $call('mailbox_imports_get', $at + ['import' => $id])['structuredContent']['state'] ?? null);
        self::assertSame('paused', $call('mailbox_imports_pause', $at + ['import' => $id])['structuredContent']['state'] ?? null);
        self::assertSame('queued', $call('mailbox_imports_resume', $at + ['import' => $id])['structuredContent']['state'] ?? null);
        self::assertSame([$id], array_column($call('mailbox_imports_list', $at)['structuredContent']['data'], 'id'));
        $cancelled = $call('mailbox_imports_cancel', $at + ['import' => $id]);
        self::assertSame(['cancelled', false], [$cancelled['structuredContent']['state'] ?? null, $cancelled['structuredContent']['token_held'] ?? null]);
        self::assertStringNotContainsString(self::TOKEN, json_encode($cancelled, JSON_THROW_ON_ERROR));
    }

    public function testTheTaskAndTheValuesKeepTheirSecrets(): void
    {
        $task = new MailboxImportSignInTask($this->services->mailboxImportService());
        self::assertSame(['mailbox_imports.sign_in', 5], [$task->name(), $task->intervalSeconds()]);
        self::assertSame('signed in 0, failed 0, waiting 0', $task->run($this->clock->now()));

        $grant = new MailImportGrant(self::TOKEN, 'person@source.example');
        $signIn = new MailImportSignIn('ABCD-1234', 'https://login.example.com/device', $this->clock->now(), 'device-code-secret');
        self::assertStringNotContainsString(self::TOKEN, print_r($grant, true));
        self::assertStringNotContainsString('device-code-secret', print_r($signIn, true));
        foreach ([fn () => new MailImportSignIn('no spaces!', 'https://login.example.com/device', $this->clock->now(), 'h'), fn () => new MailImportSignIn('ABCD', 'http://login.example.com/device', $this->clock->now(), 'h'), fn () => new MailImportGrant('', null), fn () => new MailImportRefused('whatever', 'x')] as $bad) {
            try {
                $bad();
                self::fail('accepted');
            } catch (\InvalidArgumentException) {
                $this->addToAssertionCount(1);
            }
        }
    }

    /** @return array{0: int, 1: ?string} */
    private function answer(\Mailkern\Http\Response $response): array
    {
        return [$response->status, $response->data()['code'] ?? null];
    }

    private function mailbox(Tenant $tenant, string $address, string $domain = 'mail.example.com'): string
    {
        if ($this->db->value('SELECT COUNT(*) FROM mail_domains WHERE domain = ?', [$domain]) == 0) {
            $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => $domain]);
        }
        return $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => $address, 'password' => self::MAILBOX_PASSWORD])->publicId;
    }
}
