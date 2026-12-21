<?php

declare(strict_types=1);

namespace Mailkern\Tests\Isolation;

use Mailkern\Api\Operation;
use Mailkern\Http\Response;
use Mailkern\Mcp\ToolCatalog;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\FakeLinkedAccountCheck;
use Mailkern\Tests\Fakes\FakeMailImportSource;
use Mailkern\Tests\Fakes\FakeWebhookHttp;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Tenant isolation, driven by the OpenAPI file so a new operation is covered the day it is added: a key
 * of one tenant, and an owner of one tenant, get 404 for every record of another tenant, over HTTP and
 * over MCP, and nothing of the other tenant changes. Callers who are not operators are refused every
 * operator operation; a person without a membership is refused every tenant operation.
 */
final class TenantIsolationTest extends AppTestCase
{
    private FakeDnsResolver $dns;

    protected function setUp(): void
    {
        parent::setUp();
        $this->dns = new FakeDnsResolver();
        $this->services->useDnsResolver($this->dns);
    }

    public function testEveryTenantOperationHidesAnotherTenantsRecordsFromAKeyOverHttp(): void
    {
        [$mine, $theirs] = [$this->tenant('Mine'), $this->tenant('Theirs')];
        $me = $this->key($mine, Scope::ALL, 'Mine');
        $checked = $this->sweep($mine, $theirs, fn (string $method, string $path, mixed $body): Response => $this->http($method, $path, $me['secret'], $body, ['If-Match' => '"v1"', 'Mailkern-Confirm' => 'x']));
        self::assertGreaterThanOrEqual(30, $checked);
    }

    public function testEveryTenantOperationHidesAnotherTenantsRecordsFromAnOwnerOverHttp(): void
    {
        [$mine, $theirs] = [$this->tenant('Mine'), $this->tenant('Theirs')];
        $owner = $this->signIn($this->member($mine, 'owner', 'owner@mine.example'));
        $checked = $this->sweep($mine, $theirs, fn (string $method, string $path, mixed $body): Response => $this->httpAs($owner, $method, $path, $body, ['If-Match' => '"v1"', 'Mailkern-Confirm' => 'x']));
        self::assertGreaterThanOrEqual(30, $checked);
    }

    public function testEveryTenantToolHidesAnotherTenantsRecordsOverMcp(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $me = $this->key($mine, Scope::ALL);
        $owner = $this->actorFor($this->member($mine, 'owner'));
        $theirKey = $this->key($theirs)['id'];
        $theirMember = $this->membershipId($this->member($theirs, 'owner'));
        $theirConnection = $this->theirConnection($theirs);
        $theirDomain = $this->theirDomain($theirs, $theirConnection);
        $theirSuppression = $this->theirSuppression($theirs, 'their.address@example.com');
        $theirMessage = $this->theirMessage($theirs, 'their.reader@example.org');
        [$theirWebhook, $theirDelivery] = $this->theirWebhook($theirs, 'Theirs');
        $theirChild = $this->theirChild($theirs, 'Their child');
        $theirNotice = $this->theirNotice($theirWebhook);
        [$theirMailDomain, $theirMailbox, $theirAppPassword] = $this->theirMail($theirs, 'their-mail.example');
        $theirEvent = (string) $this->db->value('SELECT public_id FROM audit_events WHERE tenant_id = ? LIMIT 1', [$theirs->id]);
        $theirTrace = 'tr_GHIJKLMNOPQRSTUVWXYZ234567.1';
        $this->services->mailTrace()->ingest([(object) ['trace_id' => $theirTrace, 'seq' => 1, 'at' => '2026-12-03T11:00:00Z', 'event' => 'stored', 'tenant' => $theirs->publicId, 'data' => (object) ['folder' => 'INBOX']]]);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mail_trace_events WHERE tenant_id = ?', [$theirs->id]));
        [$theirRule, $theirHeld, $theirReport] = $this->theirLists($theirs, $theirMailbox, $theirTrace);
        $theirImport = $this->theirImport($theirs, $theirMailbox);
        $theirLinked = $this->theirLinkedAccount($theirs, $theirMailbox);
        $before = $this->snapshot($theirs->id);

        $checked = 0;
        foreach ($this->services->openApi()->operations() as $op) {
            if ($op->access !== 'tenant' || $op->mcpTool === null || !str_contains($op->path, '{')) {
                continue;
            }
            $arguments = array_intersect_key(['tenant' => $theirs->publicId, 'key' => $theirKey, 'member' => $theirMember, 'connection' => $theirConnection, 'domain' => $theirDomain, 'suppression' => $theirSuppression, 'message' => $theirMessage, 'event' => $theirEvent, 'notice' => $theirNotice, 'webhook' => $theirWebhook, 'delivery' => $theirDelivery, 'child' => $theirChild, 'mail_domain' => $theirMailDomain, 'mailbox' => $theirMailbox, 'shared_mailbox' => $this->sharedOf($theirs), 'app_password' => $theirAppPassword, 'import' => $theirImport, 'linked_account' => $theirLinked,'trace' => $theirTrace, 'rule' => $theirRule, 'held' => $theirHeld, 'report' => $theirReport, 'calendar' => '0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d', 'book' => '1a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d', 'contact' => 'YWxwaGEudmNm', 'note' => 'n0123456789abcdef01234567', 'device' => 'abcdef0123456789', 'extension' => 'devsync', 'todo' => 'ev0f3a5c7e9b1d2f4a6c8e0b2d4f6a8c0e', 'comment' => 'tc4d1e8a90b7c24f5e8a1b3c5d7e9f0a2b'], array_flip(array_column($op->parametersIn('path'), 'name')));
            $arguments += match ($op->id) {
                'api_keys.create', 'child_tenants.create', 'mailbox_app_passwords.create' => ['name' => 'Sneaky'],
                'members.create' => ['email' => 'nobody@example.com', 'name' => 'Sneaky'],
                'ses_connections.create' => ['name' => 'Sneaky', 'region' => 'eu-west-1', 'access_key_id' => 'AKIASNEAKYSNEAKY01', 'secret_access_key' => 'sneaky-secret-access-key'],
                'domains.create' => ['domain' => 'sneaky.example', 'ses_connection_id' => $theirConnection],
                'suppressions.create' => ['email' => 'sneaky@example.com'],
                'suppressions.import' => ['csv' => "sneaky@example.com\n"],
                'webhooks.create' => ['url' => 'https://203.0.113.10/sneaky', 'event_types' => ['*']],
                'mail_domains.create' => ['domain' => 'sneaky-mail.example'],
                'mailboxes.create' => ['address' => 'sneaky@their-mail.example', 'password' => 'mailkern-sneaky-password'],
                'mailboxes.update' => ['password' => 'mailkern-sneaky-password'],
                'shared_mailboxes.create' => ['address' => 'sneaky@their-mail.example'],
                'shared_mailboxes.add_member' => ['mailbox' => $theirMailbox],
                'spam_policy.update' => ['tag' => 1],
                'sender_rules.create' => ['sender' => 'sneaky.example', 'action' => 'allow'],
                'messages.send' => ['from' => 'sneaky@theirs-published.example', 'to' => ['sneaky@example.com'], 'subject' => 'Sneaky', 'text' => 'Sneaky'],
                'messages.send_mime' => ['from' => 'sneaky@theirs-published.example', 'to' => ['sneaky@example.com'], 'raw' => "From: sneaky@theirs-published.example\r\nSubject: Sneaky\r\n\r\nSneaky"],
                'calendar_events.answer' => ['answer' => 'accepted'],
                'calendars.import', 'address_books.import' => ['data' => "BEGIN:VCARD\r\nEND:VCARD\r\n"],
                'mailbox_setup.profile_link' => ['device' => 'Sneaky'],
                'mailbox_imports.create' => ['source' => 'microsoft_365'],
                'import_settings.update' => ['microsoft_365' => null],
                'import_settings.test_app' => ['microsoft_365' => ['client_id' => '11111111-2222-3333-4444-555555555555']],
                'linked_accounts.create', 'linked_accounts.check' => ['address' => 'sneaky@example.net', 'preset' => 'gmail', 'password' => 'sneaky-password'],
                'todos.create', 'todos.update' => ['title' => 'Sneaky'],
                'todos.list', 'todo_tags.list' => ['time_zone' => 'Europe/Copenhagen'],
                'todo_comments.create' => ['todo' => 'ev0f3a5c7e9b1d2f4a6c8e0b2d4f6a8c0e', 'text' => 'Sneaky'],
                'todo_comments.update' => ['text' => 'Sneaky'],
                'discovery.search', 'discovery.export' => ['case' => 'Sneaky'],
                'calendar_copy_rules.create' => ['calendar_a' => '0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d', 'calendar_b' => '1a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d'],
                'tenants.mail_defaults_update' => ['quota' => ['bytes' => 1048576]],
                default => [],
            };
            if (str_ends_with($op->id, '.update') && !in_array($op->id, ToolCatalog::WITHOUT_IF_MATCH, true)) {
                $arguments['version'] = 1;
            }
            foreach ([$me['actor'], $owner] as $actor) {
                $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $op->mcpTool, 'arguments' => $arguments]], $actor);
                self::assertTrue($answer['result']['isError'], $op->mcpTool);
                self::assertSame(404, $answer['result']['structuredContent']['status'], $op->mcpTool . ' ' . json_encode($answer));
                $checked++;
            }
        }
        self::assertGreaterThanOrEqual(60, $checked);
        self::assertSame($before, $this->snapshot($theirs->id));
        self::assertSame([], $this->dns->lookups, 'No DNS lookup for another tenant\'s domain.');
    }

    public function testTheTenantListsOfAKeyNeverContainAnotherTenantsRows(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $me = $this->key($mine, Scope::ALL);
        $this->key($theirs);
        $this->key($theirs, name: 'Another');
        $this->member($mine);
        $this->member($theirs);
        $keys = $this->http('GET', "/v1/tenants/{$mine->publicId}/api-keys", $me['secret'], query: ['state' => 'all', 'q' => 'key']);
        self::assertSame([$mine->publicId], array_values(array_unique(array_column($keys->data()['data'], 'tenant_id'))));
        $members = $this->http('GET', "/v1/tenants/{$mine->publicId}/members", $me['secret'], query: ['state' => 'all']);
        self::assertSame([$mine->publicId], array_values(array_unique(array_column($members->data()['data'], 'tenant_id'))));

        // The same address suppressed in both tenants: each sees only its own, by list, search, export and the sending path's lookup.
        $this->theirSuppression($mine, 'shared@example.com');
        $this->theirSuppression($theirs, 'shared@example.com');
        $this->theirSuppression($theirs, 'theirs.only@example.com');
        $suppressions = $this->http('GET', "/v1/tenants/{$mine->publicId}/suppressions", $me['secret'], query: ['state' => 'all']);
        self::assertSame([[$mine->publicId], ['shared@example.com']], [array_values(array_unique(array_column($suppressions->data()['data'], 'tenant_id'))), array_column($suppressions->data()['data'], 'email')]);
        self::assertSame([], $this->http('GET', "/v1/tenants/{$mine->publicId}/suppressions", $me['secret'], query: ['q' => 'theirs.only@example.com'])->data()['data']);
        $export = $this->http('GET', "/v1/tenants/{$mine->publicId}/suppressions/export", $me['secret'], query: ['state' => 'all'])->data();
        self::assertSame(1, $export['count']);
        self::assertStringNotContainsString('theirs.only', $export['csv']);
        $list = $this->services->suppressionList();
        self::assertSame([], $list->activeReasons($mine->id, (string) $list->hashOf('theirs.only@example.com')), "Another tenant's suppression never stops this tenant's mail.");
        // The same recipient in both tenants: each lists, searches and filters only its own message.
        $this->theirDomain($mine, $this->theirConnection($mine, 'Mine'), 'mine-published.example');
        $this->theirDomain($theirs, $this->theirConnection($theirs), 'theirs-published.example');
        $this->tick();
        $myMessage = $this->services->messageService()->send($this->operatorActor(), $mine->publicId, ['from' => 'news@mine-published.example', 'to' => ['shared@example.com'], 'subject' => 'Mine', 'text' => 'Mine'])['messages'][0]->publicId;
        $theirMessage = $this->theirMessage($theirs, 'shared@example.com');
        $messages = $this->http('GET', "/v1/tenants/{$mine->publicId}/messages", $me['secret'], query: ['state' => 'all']);
        self::assertSame([$myMessage], array_column($messages->data()['data'], 'id'));
        self::assertSame([$myMessage], array_column($this->http('GET', "/v1/tenants/{$mine->publicId}/messages", $me['secret'], query: ['to' => 'shared@example.com'])->data()['data'], 'id'));
        self::assertSame([], $this->http('GET', "/v1/tenants/{$mine->publicId}/messages", $me['secret'], query: ['q' => $theirMessage])->data()['data']);
        self::assertSame([], $this->http('GET', "/v1/tenants/{$mine->publicId}/messages", $me['secret'], query: ['q' => 'Their news'])->data()['data']);

        // Mail domains and mailboxes: each tenant lists and searches only its own, deleted ones included.
        [$myMailDomain, $myMailbox] = $this->theirMail($mine, 'mine-mail.example');
        $this->theirMail($theirs, 'theirs-mail.example');
        $this->theirMail($theirs, 'theirs-old-mail.example', deleted: true);
        self::assertSame([$myMailDomain], array_column($this->http('GET', "/v1/tenants/{$mine->publicId}/mail-domains", $me['secret'], query: ['state' => 'all'])->data()['data'], 'id'));
        self::assertSame([$myMailbox], array_column($this->http('GET', "/v1/tenants/{$mine->publicId}/mailboxes", $me['secret'], query: ['state' => 'all'])->data()['data'], 'id'));
        self::assertSame([], $this->http('GET', "/v1/tenants/{$mine->publicId}/mailboxes", $me['secret'], query: ['state' => 'all', 'q' => 'theirs'])->data()['data']);

        $audit = $this->http('GET', '/v1/audit-events', $me['secret'], query: ['limit' => '100']);
        self::assertSame([$mine->publicId], array_values(array_unique(array_column($audit->data()['data'], 'tenant_id'))));
    }

    public function testAMemberReadsOnlyTheirOwnTenantsAuditAndMembers(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $person = $this->member($mine, 'viewer');
        $this->member($theirs);
        $this->key($theirs);
        $session = $this->signIn($person);

        $audit = $this->httpAs($session, 'GET', '/v1/audit-events', query: ['tenant' => $mine->publicId, 'limit' => '100']);
        self::assertSame(200, $audit->status);
        self::assertSame([$mine->publicId], array_values(array_unique(array_column($audit->data()['data'], 'tenant_id'))));
        self::assertSame(404, $this->httpAs($session, 'GET', '/v1/audit-events', query: ['tenant' => $theirs->publicId])->status);
        $unnamed = $this->httpAs($session, 'GET', '/v1/audit-events');
        self::assertSame([422, '/tenant'], [$unnamed->status, $unnamed->data()['errors'][0]['pointer'] ?? null], 'A member names the tenant.');
        $platformEvent = (string) $this->db->value("SELECT public_id FROM audit_events WHERE tenant_id IS NULL AND action = 'user.created' LIMIT 1");
        self::assertSame(404, $this->httpAs($session, 'GET', "/v1/audit-events/$platformEvent")->status, 'Platform events are for operators.');

        $members = $this->httpAs($session, 'GET', "/v1/tenants/{$mine->publicId}/members");
        self::assertSame([$person->email], array_column($members->data()['data'], 'email'));
        self::assertSame(404, $this->httpAs($session, 'GET', "/v1/tenants/{$theirs->publicId}/members")->status);
    }

    public function testAPersonWithoutAMembershipIsRefusedEveryTenantOperation(): void
    {
        $tenant = $this->tenant();
        $person = $this->signIn($this->plainUser());
        $checked = 0;
        foreach ($this->services->openApi()->operations() as $op) {
            if ($op->access !== 'tenant') {
                continue;
            }
            $path = strtr($op->path, ['{tenant}' => $tenant->publicId, '{key}' => 'key_00000000000000000000000000', '{member}' => 'mem_00000000000000000000000000', '{connection}' => 'conn_00000000000000000000000000', '{domain}' => 'dom_00000000000000000000000000', '{suppression}' => 'sup_00000000000000000000000000', '{message}' => 'msg_00000000000000000000000000', '{event}' => 'aud_00000000000000000000000000', '{webhook}' => 'whk_00000000000000000000000000', '{delivery}' => 'whd_00000000000000000000000000', '{child}' => 'tnt_00000000000000000000000000']);
            $response = $this->httpAs($person, $op->method, $path, $this->body($op));
            self::assertSame([403, 'member_required'], [$response->status, $response->data()['code'] ?? null], "$op->id $path");
            $checked++;
        }
        self::assertGreaterThanOrEqual(18, $checked);
    }

    public function testPeopleWhoAreNotOperatorsAndKeysAreRefusedEveryOperatorOperation(): void
    {
        $tenant = $this->tenant();
        $key = $this->key($tenant, Scope::ALL);
        $person = $this->signIn($this->plainUser());
        $owner = $this->signIn($this->member($tenant, 'owner'));
        $target = $this->operator('target@example.com');
        $before = (int) $this->db->value('SELECT COUNT(*) FROM audit_events');
        $checked = 0;
        foreach ($this->services->openApi()->operations() as $op) {
            if ($op->access !== 'operator') {
                continue;
            }
            $path = strtr($op->path, ['{tenant}' => $tenant->publicId, '{user}' => $target->publicId, '{session}' => 'ses_00000000000000000000000000']);
            $body = $op->requestSchema === null ? null : new \stdClass();
            foreach ([$this->http($op->method, $path, $key['secret'], $body), $this->httpAs($person, $op->method, $path, $body), $this->httpAs($owner, $op->method, $path, $body)] as $response) {
                self::assertSame([403, 'operator_required'], [$response->status, $response->data()['code'] ?? null], "$op->id $path");
                $checked++;
            }
        }
        self::assertGreaterThanOrEqual(45, $checked);
        self::assertSame($before, (int) $this->db->value('SELECT COUNT(*) FROM audit_events'), 'Refused calls change nothing.');
    }

    /**
     * Calls every tenant operation that names a record, with another tenant's records, and asserts 404
     * with the problem shape. Records of the caller's own tenant are used only where the path also
     * names a record of the other tenant.
     *
     * @param \Closure(string, string, mixed): Response $send
     */
    private function sweep(Tenant $mine, Tenant $theirs, \Closure $send): int
    {
        $theirKey = $this->key($theirs, Scope::ALL, 'Theirs');
        $this->services->apiKeyService()->delete($theirKey['actor'], $theirs->publicId, $theirKey['id']);
        $theirKey2 = $this->key($theirs, Scope::ALL, 'Theirs live')['id'];
        $theirOwner = $this->membershipId($this->member($theirs, 'owner'));
        // An invited account on its initial password: if isolation broke, members.initial_password would hand out a password to it.
        $theirViewer = $this->services->membershipService()->add($this->operatorActor(), $theirs->publicId, ['email' => 'invited@theirs.example', 'name' => 'Invited', 'role' => 'viewer'])->membership->publicId;
        // A working connection with a stored key, and a deleted one: if isolation broke, check would call AWS with their key.
        $theirConnection = $this->theirConnection($theirs);
        $theirDeletedConnection = $this->theirConnection($theirs, 'Theirs deleted');
        $this->services->sesConnectionService()->delete($this->operatorActor(), $theirs->publicId, $theirDeletedConnection);
        // A verified domain with its records, and a deleted one: if isolation broke, check would call SES and DNS.
        $theirDomain = $this->theirDomain($theirs, $theirConnection);
        $theirDeletedDomain = $this->theirDomain($theirs, $theirConnection, 'deleted-published.example');
        $this->services->domainService()->delete($this->operatorActor(), $theirs->publicId, $theirDeletedDomain);
        // A live suppression and a released one: if isolation broke, a sneaky request would read, release or erase their addresses.
        $theirSuppression = $this->theirSuppression($theirs, 'their.address@example.com');
        $theirReleasedSuppression = $this->theirSuppression($theirs, 'their.released@example.com');
        $this->services->suppressionService()->delete($this->operatorActor(), $theirs->publicId, $theirReleasedSuppression);
        // A queued message and a hidden one: if isolation broke, a sneaky request would read their recipients, cancel or erase their mail.
        $theirMessage = $this->theirMessage($theirs, 'their.reader@example.org');
        $theirHiddenMessage = $this->theirMessage($theirs, 'their.hidden@example.org');
        $this->services->messageService()->cancel($this->operatorActor(), $theirs->publicId, $theirHiddenMessage);
        $this->services->messageService()->delete($this->operatorActor(), $theirs->publicId, $theirHiddenMessage);
        // A live webhook endpoint and a deleted one, each with a delivery.
        [$theirWebhook, $theirDelivery] = $this->theirWebhook($theirs, 'Theirs');
        [$theirDeletedWebhook, $theirDeletedDelivery] = $this->theirWebhook($theirs, 'Theirs deleted', deleted: true);
        // A live child tenant of theirs and a deleted one (slice 12): another tenant's key reaches neither, in its own
        // path or as a child named under its own tenant.
        $theirChild = $this->theirChild($theirs, 'Their child');
        $theirDeletedChild = $this->theirChild($theirs, 'Their deleted child');
        $this->services->tenantService()->deleteChild($this->operatorActor(), $theirs->publicId, $theirDeletedChild);
        $theirNotice = $this->theirNotice($theirWebhook);
        // A mail domain with a mailbox, and a deleted pair (#417): if isolation broke, a sneaky request would set their
        // mailbox's password, read it, or erase it.
        [$theirMailDomain, $theirMailbox, $theirAppPassword] = $this->theirMail($theirs, 'their-mail.example');
        [$theirDeletedMailDomain, $theirDeletedMailbox] = $this->theirMail($theirs, 'their-deleted-mail.example', deleted: true);
        $theirEvent = (string) $this->db->value('SELECT public_id FROM audit_events WHERE tenant_id = ? LIMIT 1', [$theirs->id]);
        $theirTrace = 'tr_GHIJKLMNOPQRSTUVWXYZ234567.1';
        $this->services->mailTrace()->ingest([(object) ['trace_id' => $theirTrace, 'seq' => 1, 'at' => '2026-12-03T11:00:00Z', 'event' => 'stored', 'tenant' => $theirs->publicId, 'data' => (object) ['folder' => 'INBOX']]]);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mail_trace_events WHERE tenant_id = ?', [$theirs->id]));
        [$theirRule, $theirHeld, $theirReport] = $this->theirLists($theirs, $theirMailbox, $theirTrace);
        $theirImport = $this->theirImport($theirs, $theirMailbox);
        $theirLinked = $this->theirLinkedAccount($theirs, $theirMailbox);
        $before = $this->snapshot($theirs->id);
        $checked = 0;
        foreach ($this->services->openApi()->operations() as $op) {
            if ($op->access !== 'tenant' || !str_contains($op->path, '{')) {
                continue; // Lists without a path parameter: covered by the list tests.
            }
            $records = [
                [$theirs->publicId, $theirKey['id'], $theirOwner, $theirDeletedConnection, $theirDeletedDomain, $theirReleasedSuppression, $theirHiddenMessage, $theirDeletedWebhook, $theirDeletedDelivery, $theirDeletedChild, $theirDeletedMailDomain, $theirDeletedMailbox],
                [$mine->publicId, $theirKey['id'], $theirOwner, $theirConnection, $theirDomain, $theirSuppression, $theirMessage, $theirWebhook, $theirDelivery, $theirChild, $theirMailDomain, $theirMailbox],
                [$theirs->publicId, $theirKey2, $theirViewer, $theirConnection, $theirDomain, $theirSuppression, $theirMessage, $theirWebhook, $theirDelivery, $theirChild, $theirMailDomain, $theirMailbox],
                // Their child itself, as the tenant of every operation.
                [$theirChild, $theirKey2, $theirViewer, $theirConnection, $theirDomain, $theirSuppression, $theirMessage, $theirWebhook, $theirDelivery, $theirDeletedChild, $theirMailDomain, $theirMailbox],
            ];
            foreach ($records as [$tenant, $key, $member, $connection, $domain, $suppression, $message, $webhook, $delivery, $child, $mailDomain, $mailbox]) {
                if ($tenant === $mine->publicId && !str_contains($op->path, '{trace}') && !str_contains($op->path, '{key}') && !str_contains($op->path, '{member}') && !str_contains($op->path, '{connection}') && !str_contains($op->path, '{domain}') && !str_contains($op->path, '{suppression}') && !str_contains($op->path, '{message}') && !str_contains($op->path, '{webhook}') && !str_contains($op->path, '{child}') && !str_contains($op->path, '{mail_domain}') && !str_contains($op->path, '{mailbox}') && !str_contains($op->path, '{shared_mailbox}') && !str_contains($op->path, '{rule}') && !str_contains($op->path, '{held}') && !str_contains($op->path, '{report}')) {
                    continue; // The caller's own tenant, without another tenant's record in the path: allowed.
                }
                $path = strtr($op->path, ['{trace}' => $theirTrace, '{tenant}' => $tenant, '{key}' => $key, '{member}' => $member, '{connection}' => $connection, '{domain}' => $domain, '{suppression}' => $suppression, '{message}' => $message, '{event}' => $theirEvent, '{notice}' => $theirNotice, '{webhook}' => $webhook, '{delivery}' => $delivery, '{child}' => $child, '{mail_domain}' => $mailDomain, '{mailbox}' => $mailbox, '{shared_mailbox}' => $this->sharedOf($theirs), '{app_password}' => $theirAppPassword, '{import}' => $theirImport, '{linked_account}' => $theirLinked,'{rule}' => $theirRule, '{held}' => $theirHeld, '{report}' => $theirReport, '{calendar}' => '0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d', '{book}' => '1a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d', '{contact}' => 'YWxwaGEudmNm', '{todo}' => 'ev0f3a5c7e9b1d2f4a6c8e0b2d4f6a8c0e', '{comment}' => 'tc4d1e8a90b7c24f5e8a1b3c5d7e9f0a2b']);
                $response = $send($op->method, $path, $this->body($op));
                self::assertSame(404, $response->status, "$op->id $path: " . $response->body);
                $this->assertMatchesResponseSchema($op->id, 404, $response->data());
                $checked++;
            }
        }
        self::assertSame($before, $this->snapshot($theirs->id), 'Nothing of the other tenant changed.');
        self::assertSame([], $this->dns->lookups, 'No DNS lookup for another tenant\'s domain.');
        return $checked;
    }

    /** @return array<string, mixed>|null a body the schema accepts, so the call reaches the tenant check */
    private function body(Operation $op): ?array
    {
        if ($op->requestSchema === null) {
            return null;
        }
        return match ($op->id) {
            'members.create' => ['email' => 'nobody@example.com', 'name' => 'Sneaky'],
            'members.update' => ['role' => 'viewer'],
            'ses_connections.create' => ['name' => 'Sneaky', 'region' => 'eu-west-1', 'access_key_id' => 'AKIASNEAKYSNEAKY01', 'secret_access_key' => 'sneaky-secret-access-key'],
            'ses_connections.update' => ['name' => 'Sneaky', 'access_key_id' => 'AKIASNEAKYSNEAKY01', 'secret_access_key' => 'sneaky-secret-access-key', 'paused' => true],
            'domains.create' => ['domain' => 'sneaky.example', 'ses_connection_id' => 'conn_00000000000000000000000000'],
            'domains.update' => ['mail_from_domain' => null],
            'suppressions.create' => ['email' => 'sneaky@example.com'],
            'suppressions.update' => ['note' => 'Sneaky'],
            'suppressions.import' => ['csv' => "sneaky@example.com\n"],
            'webhooks.create' => ['url' => 'https://203.0.113.10/sneaky', 'event_types' => ['*']],
            'webhooks.update' => ['description' => 'Sneaky'],
            'messages.send' => ['from' => 'sneaky@theirs-published.example', 'to' => ['sneaky@example.com'], 'subject' => 'Sneaky', 'text' => 'Sneaky'],
            'messages.send_mime' => ['from' => 'sneaky@theirs-published.example', 'to' => ['sneaky@example.com'], 'raw' => "From: sneaky@theirs-published.example\r\nSubject: Sneaky\r\n\r\nSneaky"],
            'messages.update' => ['tags' => ['sneaky' => 'yes']],
            'mail_domains.create' => ['domain' => 'sneaky-mail.example'],
            'mail_domains.update' => ['inbound_enabled' => false],
            'mailboxes.create' => ['address' => 'sneaky@their-mail.example', 'password' => 'mailkern-sneaky-password'],
            'mailboxes.update' => ['password' => 'mailkern-sneaky-password', 'state' => 'paused'],
            'shared_mailboxes.create' => ['address' => 'sneaky@their-mail.example'],
            'shared_mailboxes.update' => ['members' => []],
            'shared_mailboxes.add_member' => ['mailbox' => 'inbox@their-mail.example'],
            'spam_policy.update' => ['tag' => 1],
            'sender_rules.create' => ['sender' => 'sneaky.example', 'action' => 'allow'],
            'quarantine.release' => ['allow_sender' => true],
            'calendar_events.answer' => ['answer' => 'accepted'],
            'calendars.import', 'address_books.import' => ['data' => "BEGIN:VCARD\r\nEND:VCARD\r\n"],
            'mailbox_setup.profile_link' => ['device' => 'Sneaky'],
            'mailbox_imports.create' => ['source' => 'microsoft_365'],
            'import_settings.update' => ['microsoft_365' => null],
            'import_settings.test_app' => ['microsoft_365' => ['client_id' => '11111111-2222-3333-4444-555555555555']],
            'domain_icons.update' => ['enabled' => true, 'key' => 'sk_sneaky0000000000'],
            'tenant_ai.update' => ['key' => 'sk-or-v1-sneaky0000000000', 'monthly_cap_usd' => 99],
            'linked_accounts.create', 'linked_accounts.check' => ['address' => 'sneaky@example.net', 'preset' => 'gmail', 'password' => 'sneaky-password'],
            'linked_accounts.update' => ['display_name' => 'Sneaky'],
            'todos.create', 'todos.update' => ['title' => 'Sneaky'],
            'todos.complete' => ['subtasks' => 'leave'],
            'todo_comments.create' => ['todo' => 'ev0f3a5c7e9b1d2f4a6c8e0b2d4f6a8c0e', 'text' => 'Sneaky'],
            'todo_comments.update' => ['text' => 'Sneaky'],
            'discovery.search', 'discovery.export' => ['case' => 'Sneaky'],
            'domain_icons.remove_icons' => ['confirm' => true],
            'calendar_copy_rules.create' => ['calendar_a' => '0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d', 'calendar_b' => '1a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d'],
            'calendar_copy_rules.update' => ['state' => 'paused'],
            'tenants.mail_defaults_update' => ['quota' => ['bytes' => 1048576]],
            default => ['name' => 'Sneaky'],
        };
    }

    /** The tenant's newest shared mailbox (theirMail makes one). */
    private function sharedOf(Tenant $tenant): string
    {
        return (string) $this->db->value("SELECT public_id FROM mailboxes WHERE tenant_id = ? AND kind = 'shared' ORDER BY id DESC LIMIT 1", [$tenant->id]);
    }

    /** A linked account of the tenant's mailbox (#1031), with every login taken. Returns its id. */
    private function theirLinkedAccount(Tenant $tenant, string $mailbox): string
    {
        $check = new FakeLinkedAccountCheck();
        $check->otherwise = 'ok'; // every login is taken: a sneaky request would link, test, change or remove one
        $this->services->useLinkedAccountCheck($check);
        return $this->services->linkedAccountService()->create($this->operatorActor(), $tenant->publicId, $mailbox, ['address' => 'their@gmail.example', 'preset' => 'gmail', 'password' => 'their-app-password'])->publicId;
    }

    /**
     * An import into the tenant's mailbox (M8.5), signed in through a fake source and queued: if isolation broke, a
     * sneaky request would read, pause or cancel it, or start another. Returns its id.
     */
    private function theirImport(Tenant $tenant, string $mailbox): string
    {
        $source = new FakeMailImportSource($this->clock);
        $this->services->useMailImportSources(FakeMailImportSource::sources($source));
        $import = $this->services->mailboxImportService()->create($this->operatorActor(), $tenant->publicId, $mailbox, ['source' => 'microsoft_365'])->publicId;
        $source->approve('FAKE-0001', 'their-refresh-token', 'their@source.example');
        $this->services->mailboxImportService()->checkSignIns();
        return $import;
    }

    /**
     * A mail domain of the tenant with one mailbox, made by an operator; deleted: the mailbox and then the domain are
     * deleted. Its mailbox has an alias and an app password (M5.2). Returns the ids of the domain, the mailbox and the app password.
     *
     * @return array{string, string, string}
     */
    private function theirMail(Tenant $tenant, string $domain, bool $deleted = false): array
    {
        $this->tick();
        $mailDomain = $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => $domain])->publicId;
        $mailbox = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => "inbox@$domain", 'aliases' => ["hello@$domain"], 'password' => 'mailkern-their-password'])->publicId;
        $appPassword = $this->services->mailboxAppPasswordService()->create($this->operatorActor(), $tenant->publicId, $mailbox, ['name' => 'Their phone'])['app_password']->publicId;
        // and a shared mailbox it is a member of (M8.2b), which sharedOf() finds
        $shared = $this->services->sharedMailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => "team@$domain", 'members' => ["inbox@$domain"]])->publicId;
        if ($deleted) {
            $this->services->sharedMailboxService()->delete($this->operatorActor(), $tenant->publicId, $shared);
            $this->services->mailboxService()->delete($this->operatorActor(), $tenant->publicId, $mailbox);
            $this->services->mailDomainService()->delete($this->operatorActor(), $tenant->publicId, $mailDomain);
        }
        return [$mailDomain, $mailbox, $appPassword];
    }

    /**
     * A block rule of the tenant's and a message held in its mailbox's quarantine (M1.11 part 3), as mk-mail's
     * quarantined event makes it, and a DMARC report one of its mailboxes received (M6.5); returns their ids.
     *
     * @return array{0: string, 1: string, 2: string}
     */
    private function theirLists(Tenant $tenant, string $mailbox, string $trace): array
    {
        $rule = (string) $this->services->senderRuleService()->create($this->operatorActor(), $tenant->publicId, ['sender' => 'their-pest.example', 'action' => 'block', 'mailbox_id' => $mailbox])['id'];
        $store = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$mailbox]);
        $this->services->mailTrace()->ingest([(object) ['trace_id' => $trace, 'seq' => (1 << 20) + 1, 'at' => '2026-12-03T11:00:01Z', 'event' => 'quarantined', 'tenant' => $tenant->publicId,
            'data' => (object) ['mailbox' => $store, 'blob' => str_repeat('ab', 16), 'blob_size' => 120, 'verdict' => 'quarantine']]]);
        $held = (string) $this->db->value('SELECT public_id FROM mail_quarantine WHERE tenant_id = ?', [$tenant->id]);
        self::assertStringStartsWith('hld_', $held);
        // their DMARC aggregate reports are on, and one report row exists (M5.6)
        $this->services->spamPolicyService()->update($this->operatorActor(), $tenant->publicId, 0, ['dmarc_reports' => true]);
        $this->db->execute(
            "INSERT INTO mail_dmarc_reports (public_id, tenant_id, policy_domain, day, report_id, messages, records, recipients, state, note, created_at) VALUES (?, ?, 'their-sender.example', '2026-12-02', 'mk20261202.x', 3, 1, 1, 'sent', 'Sent.', '2026-12-03 00:00:00')",
            [\Mailkern\Kernel\Ids::make('dmr'), $tenant->id],
        );
        // and a quarantine digest of their mailbox (M6.4)
        $this->db->execute(
            "INSERT INTO mail_quarantine_digests (public_id, tenant_id, mailbox_id, frequency, period_start, digest_id, held, listed, state, note, uid, created_at) VALUES (?, ?, (SELECT id FROM mailboxes WHERE public_id = ?), 'daily', '2026-12-02', ?, 1, 1, 'sent', 'Put into the Inbox.', 1, '2026-12-03 00:10:00')",
            [\Mailkern\Kernel\Ids::make('qdg'), $tenant->id, $mailbox, str_repeat('ef', 16)],
        );
        // and a DMARC report one of their mailboxes received (M6.5)
        $report = \Mailkern\Kernel\Ids::make('irp');
        $this->db->execute(
            "INSERT INTO mail_inbound_reports (public_id, tenant_id, mailbox_id, kind, org_name, report_id, report_key, policy_domain, policy, begin_at, end_at, messages, passed, failed, records, skipped, rows_dropped, summary_rows, received_at, created_at)"
            . " VALUES (?, ?, (SELECT id FROM mailboxes WHERE public_id = ?), 'dmarc', 'receiver.example', 'r1', ?, 'their-mail.example', 'none', '2026-12-02 00:00:00', '2026-12-03 00:00:00', 3, 3, 0, 1, 0, 0, '[]', '2026-12-03 01:00:00', '2026-12-03 01:00:00')",
            [$report, $tenant->id, $mailbox, str_repeat('cd', 32)],
        );
        return [$rule, $held, $report];
    }

    /** A queued message of the tenant from its verified domain theirs-published.example, sent by an operator; returns its id. */
    private function theirMessage(Tenant $tenant, string $to): string
    {
        $this->tick();
        return $this->services->messageService()->send($this->operatorActor(), $tenant->publicId, [
            'from' => 'news@theirs-published.example', 'to' => [$to], 'subject' => 'Their news', 'text' => 'Only for them.',
        ])['messages'][0]->publicId;
    }

    /** A suppression of a tenant, added by an operator; returns its id. */
    private function theirSuppression(Tenant $tenant, string $email): string
    {
        $this->tick();
        return $this->services->suppressionService()->create($this->operatorActor(), $tenant->publicId, ['email' => $email])->publicId;
    }

    /**
     * A sending domain of the other tenant, checked once through scripted SES and DNS fakes (the name holds
     * "published", so it is verified). From then on DNS is a fresh fake whose lookups are asserted empty.
     */
    private function theirDomain(Tenant $theirs, string $connection, string $domain = 'theirs-published.example'): string
    {
        $this->services->useSesApis(RecordingSesClient::scripted());
        $this->services->useDnsResolver(FakeDnsResolver::scripted());
        $id = $this->services->domainService()->create($this->operatorActor(), $theirs->publicId, ['domain' => $domain, 'ses_connection_id' => $connection])->publicId;
        $this->services->useSesApis(new RecordingSesClient());
        $this->dns = new FakeDnsResolver();
        $this->services->useDnsResolver($this->dns);
        return $id;
    }

    /**
     * An SES connection of the other tenant with a stored key, checked once through a recorded AWS. From
     * then on AWS is strict and expects nothing: a call made by a sneaky request fails the test.
     */
    private function theirConnection(Tenant $theirs, string $name = 'Theirs'): string
    {
        $aws = RecordingSesClient::scripted();
        $this->services->useSesApis($aws);
        $id = $this->services->sesConnectionService()->create($this->operatorActor(), $theirs->publicId, ['name' => $name, 'region' => 'eu-west-1', 'access_key_id' => 'AKIATHEIRSTHEIRS01', 'secret_access_key' => 'their-secret-access-key'])->publicId;
        $this->services->useSesApis(new RecordingSesClient());
        return $id;
    }

    /** A child tenant of the tenant, created by an operator; returns its id. */
    private function theirChild(Tenant $parent, string $name): string
    {
        $this->tick();
        return $this->services->tenantService()->createChild($this->operatorActor(), $parent->publicId, ['name' => $name])->publicId;
    }

    private function membershipId(\Mailkern\Users\User $user): string
    {
        return (string) $this->db->value('SELECT public_id FROM memberships WHERE user_id = ? ORDER BY id DESC LIMIT 1', [$user->id]);
    }

    /** @return array<string, mixed> */
    /**
     * A webhook endpoint of the tenant with one finished delivery (a test event), optionally deleted afterwards:
     * if isolation broke, a sneaky request would read the delivery's body, redeliver it, rotate or erase the endpoint.
     *
     * @return array{0: string, 1: string} the endpoint's and the delivery's ids
     */
    private function theirWebhook(Tenant $tenant, string $description, bool $deleted = false): array
    {
        $this->services->useWebhookHttp(new FakeWebhookHttp());
        $endpoint = $this->services->webhookService()->create($this->operatorActor(), $tenant->publicId, ['url' => 'http://127.0.0.1:9/theirs/ok', 'description' => $description, 'event_types' => ['*']])['endpoint']->publicId;
        $delivery = $this->services->webhookService()->test($this->operatorActor(), $tenant->publicId, $endpoint)->publicId;
        if ($deleted) {
            $this->services->webhookService()->delete($this->operatorActor(), $tenant->publicId, $endpoint);
        }
        return [$endpoint, $delivery];
    }

    /** A notice of theirs (#304): the endpoint disabled by Mailkern, as after its failure streak. */
    private function theirNotice(string $endpointPublicId): string
    {
        $endpoint = $this->services->webhookEndpointRepository()->find($endpointPublicId) ?? throw new \LogicException('no endpoint');
        return $this->services->noticeService()->endpointDisabled($endpoint, 'Disabled after 50 consecutive failed deliveries.')->publicId;
    }

    private function snapshot(int $tenantId): array
    {
        return [
            'tenant' => $this->db->row('SELECT * FROM tenants WHERE id = ?', [$tenantId]),
            'children' => $this->db->rows('SELECT * FROM tenants WHERE parent_tenant_id = ? ORDER BY id', [$tenantId]),
            'keys' => $this->db->rows('SELECT id, name, scopes, version, deleted_at FROM api_keys WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'members' => $this->db->rows('SELECT id, user_id, role, version, deleted_at FROM memberships WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'audit' => (int) $this->db->value('SELECT COUNT(*) FROM audit_events WHERE tenant_id = ?', [$tenantId]),
            // No account was created, no initial password was made or replaced.
            'users' => $this->db->rows('SELECT id, email, password_hash, must_change_password, version FROM users ORDER BY id'),
            'connections' => $this->db->rows('SELECT * FROM ses_connections WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'quota_samples' => (int) $this->db->value('SELECT COUNT(*) FROM ses_quota_samples WHERE tenant_id = ?', [$tenantId]),
            'domains' => $this->db->rows('SELECT * FROM sending_domains WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'webhooks' => $this->db->rows('SELECT * FROM webhook_endpoints WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'webhook_deliveries' => $this->db->rows('SELECT * FROM webhook_deliveries WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'mailbox_imports' => $this->db->rows('SELECT * FROM mailbox_imports WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'import_settings' => $this->db->row('SELECT * FROM tenant_import_settings WHERE tenant_id = ?', [$tenantId]),
            'domain_icons' => $this->db->row('SELECT * FROM tenant_domain_icons WHERE tenant_id = ?', [$tenantId]),
            'tenant_ai' => $this->db->row('SELECT * FROM tenant_ai_settings WHERE tenant_id = ?', [$tenantId]),
            'tenant_ai_usage' => $this->db->rows('SELECT * FROM tenant_ai_usage WHERE tenant_id = ? ORDER BY month', [$tenantId]),
            'linked_accounts' => $this->db->rows('SELECT * FROM linked_accounts WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'notices' => $this->db->rows('SELECT * FROM notices WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'dns_records' => $this->db->rows('SELECT * FROM dns_records WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'key_domains' => $this->db->rows('SELECT * FROM api_key_domains WHERE tenant_id = ? ORDER BY api_key_id, sending_domain_id', [$tenantId]),
            'suppressions' => $this->db->rows('SELECT * FROM suppressions WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'messages' => $this->db->rows('SELECT * FROM messages WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'message_bodies' => $this->db->rows('SELECT id, public_id, idempotency_key, request_hash, size_bytes FROM message_bodies WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'delivery_attempts' => $this->db->rows('SELECT * FROM delivery_attempts WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'delivery_events' => $this->db->rows('SELECT * FROM delivery_events WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'jobs' => $this->db->rows('SELECT id, type, state, available_at FROM jobs WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'mail_domains' => $this->db->rows('SELECT * FROM mail_domains WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'mailboxes' => $this->db->rows('SELECT * FROM mailboxes WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'mail_aliases' => $this->db->rows('SELECT * FROM mail_aliases WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'app_passwords' => $this->db->rows('SELECT * FROM mailbox_app_passwords WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'sender_rules' => $this->db->rows('SELECT * FROM mail_sender_rules WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'quarantine' => $this->db->rows('SELECT * FROM mail_quarantine WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'spam_policy' => $this->db->row('SELECT * FROM mail_spam_policies WHERE tenant_id = ?', [$tenantId]),
            'dmarc_reports' => $this->db->rows('SELECT * FROM mail_dmarc_reports WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'quarantine_digests' => $this->db->rows('SELECT * FROM mail_quarantine_digests WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'inbound_reports' => $this->db->rows('SELECT * FROM mail_inbound_reports WHERE tenant_id = ? ORDER BY id', [$tenantId]),
            'all_sender_rules' => (int) $this->db->value('SELECT COUNT(*) FROM mail_sender_rules'),
            'all_trace_events' => (int) $this->db->value('SELECT COUNT(*) FROM mail_trace_events'),
            // No mail domain, mailbox, alias or app password was added anywhere by a refused call.
            'all_mail_domains' => (int) $this->db->value('SELECT COUNT(*) FROM mail_domains'),
            'all_mailboxes' => (int) $this->db->value('SELECT COUNT(*) FROM mailboxes'),
            'all_mail_aliases' => (int) $this->db->value('SELECT COUNT(*) FROM mail_aliases'),
            'all_app_passwords' => (int) $this->db->value('SELECT COUNT(*) FROM mailbox_app_passwords'),
        ];
    }
}
