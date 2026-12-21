<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Mcp\ToolCatalog;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/** The OpenAPI file is the contract: every route is described, every description is served and consistent. */
final class OpenApiContractTest extends AppTestCase
{
    public function testEveryApiRouteIsAnOperationAndEveryOperationIsRouted(): void
    {
        $routes = [];
        foreach ($this->services->httpKernel()->router()->routes() as $route) {
            if (str_starts_with($route['path'], '/v1/')) {
                $routes[] = $route['method'] . ' ' . $route['path'];
            }
        }
        $operations = array_map(static fn ($op): string => $op->method . ' ' . $op->path, array_values($this->services->openApi()->operations()));
        sort($routes);
        sort($operations);
        self::assertSame($operations, $routes);
    }

    public function testEveryOperationFollowsTheConventions(): void
    {
        foreach ($this->services->openApi()->operations() as $op) {
            self::assertMatchesRegularExpression('/^[a-z_]+(\.[a-z_]+)+$/', $op->id);
            self::assertContains($op->access, ['any', 'user', 'operator', 'tenant', 'key', 'public'], $op->id);
            self::assertNotSame('', $op->summary, $op->id);
            self::assertSame(mb_strtoupper(mb_substr($op->summary, 0, 1)) . mb_substr($op->summary, 1), $op->summary, "$op->id: summaries start with a capital");
            if ($op->access === 'public') {
                // Only the SNS feedback endpoint: no caller signs in, the signed message is the proof, and every
                // refusal is the same neutral 403. It is no tool and takes no scope.
                self::assertSame('feedback.ses', $op->id, 'the only public operation');
                self::assertNull($op->mcpTool, $op->id);
                self::assertNull($op->scope, $op->id);
                self::assertArrayNotHasKey('401', $op->responses, $op->id);
                self::assertArrayHasKey('403', $op->responses, $op->id);
                continue;
            }
            self::assertArrayHasKey('401', $op->responses, "$op->id must describe 401");
            if ($op->access !== 'any') {
                self::assertArrayHasKey('403', $op->responses, "$op->id must describe 403");
            }
            if ($op->scope !== null) {
                self::assertContains($op->scope, Scope::ALL, $op->id);
                self::assertContains($op->access, ['tenant', 'key'], "$op->id: only tenant and key operations take a scope");
            }
            if ($op->access === 'key') {
                // The SMTP intake's two operations (the SMTP password is an API key, slice 11) and AI assist's five
                // (#1466: their rate limit and audit line are per API key).
                $ai = ['ai.translate', 'ai.rewrite', 'ai.summarize', 'ai.draft_reply', 'ai.suggest_subject'];
                self::assertContains($op->id, ['smtp.auth', 'smtp.submit', ...$ai], 'the only key operations');
                self::assertSame(in_array($op->id, $ai, true) ? 'ai:use' : 'smtp:send', $op->scope, $op->id);
            }
            if ($op->access === 'tenant') {
                self::assertNotNull($op->scope, "$op->id: a tenant operation names the scope a key needs");
            }
            if ($op->requestSchema !== null) {
                self::assertArrayHasKey('422', $op->responses, "$op->id takes a body, so it must describe 422");
                self::assertFalse($op->requestSchema['additionalProperties'] ?? true, "$op->id: request bodies refuse unknown fields");
            }
            // me.update edits your own profile, which only you change, so it takes no If-Match.
            // What the mail server keeps has no numbered version: a todo's is a text in the body (docs/TODOS.md).
            if (in_array($op->id, ToolCatalog::WITHOUT_IF_MATCH, true)) {
                self::assertSame('PATCH', $op->method);
                self::assertSame([], $op->parametersIn('header'), $op->id);
                self::assertNotSame('integer', $op->requestSchema['properties']['version']['type'] ?? null, $op->id);
            } elseif (str_ends_with($op->id, '.update') && $op->id !== 'me.update') {
                self::assertSame('PATCH', $op->method);
                self::assertSame(['If-Match'], array_column($op->parametersIn('header'), 'name'), $op->id);
                foreach (['412', '428'] as $status) {
                    self::assertArrayHasKey($status, $op->responses, "$op->id must describe $status");
                }
            }
            if (str_ends_with($op->id, '.delete_permanently')) {
                self::assertSame(['Mailkern-Confirm'], array_column($op->parametersIn('header'), 'name'), $op->id);
                foreach (['204', '409', '428'] as $status) {
                    self::assertArrayHasKey($status, $op->responses, "$op->id must describe $status");
                }
            }
            foreach ($op->responses as $status => $schema) {
                if ((int) $status >= 400) {
                    self::assertSame(['type', 'title', 'status', 'code'], $schema['required'] ?? null, "$op->id $status is a problem");
                }
            }
        }
    }

    public function testEveryResourceHasTheFullSetOfOperations(): void
    {
        $ids = array_keys($this->services->openApi()->operations());
        foreach (['tenants', 'users', 'api_keys', 'members', 'ses_connections', 'domains', 'suppressions', 'mail_domains', 'mailboxes'] as $resource) {
            foreach (['list', 'create', 'get', 'update', 'delete', 'restore', 'permanent_delete_preview', 'delete_permanently'] as $action) {
                self::assertContains("$resource.$action", $ids);
            }
        }
        // Messages are created by sending, and a queued one can be cancelled; the rest is the same set.
        foreach (['list', 'send', 'send_mime', 'get', 'timeline', 'update', 'cancel', 'delete', 'restore', 'permanent_delete_preview', 'delete_permanently'] as $action) {
            self::assertContains("messages.$action", $ids);
        }
    }

    /** Driven by x-mailkern-scope: a key holding every scope but the one an operation needs is refused. */
    public function testEveryScopedOperationRefusesAKeyWithoutItsScope(): void
    {
        $tenant = $this->tenant();
        $target = $this->key($tenant, name: 'Target')['id'];
        $event = (string) $this->db->value('SELECT public_id FROM audit_events WHERE tenant_id = ? LIMIT 1', [$tenant->id]);
        $this->member($tenant, 'owner');
        $member = (string) $this->db->value('SELECT public_id FROM memberships WHERE tenant_id = ? LIMIT 1', [$tenant->id]);
        $connection = $this->services->sesConnectionService()->create($this->operatorActor(), $tenant->publicId, ['region' => 'eu-west-1'])->publicId;
        $params = ['tenant' => $tenant->publicId, 'key' => $target, 'member' => $member, 'connection' => $connection, 'domain' => 'dom_00000000000000000000000000', 'suppression' => 'sup_00000000000000000000000000', 'message' => 'msg_00000000000000000000000000', 'event' => $event, 'webhook' => 'whk_00000000000000000000000000', 'delivery' => 'whd_00000000000000000000000000', 'mail_domain' => 'mdm_00000000000000000000000000', 'mailbox' => 'mbx_00000000000000000000000000', 'rule' => 'srl_00000000000000000000000000', 'held' => 'hld_00000000000000000000000000'];
        $checked = 0;
        foreach ($this->services->openApi()->operations() as $op) {
            if ($op->scope === null) {
                continue;
            }
            $actor = $this->key($tenant, array_values(array_diff(Scope::ALL, [$op->scope])), 'Without ' . $op->scope)['actor'];
            $result = $this->call($actor, $op->id, $params, [], $op->requestSchema === null ? null : new \stdClass(), ['if-match' => '"v1"', 'mailkern-confirm' => 'x']);
            self::assertSame([403, 'missing_scope'], [$result->status, $result->errorCode()], $op->id);
            $checked++;
        }
        self::assertGreaterThanOrEqual(10, $checked);
    }

    /** Driven by x-mailkern-scope and the roles: a member whose role lacks an operation's scope is refused it, over HTTP. */
    public function testEveryScopedOperationRefusesAMemberWhoseRoleLacksItsScope(): void
    {
        $tenant = $this->tenant();
        $owner = $this->member($tenant, 'owner');
        $target = $this->key($tenant, name: 'Target')['id'];
        $member = (string) $this->db->value('SELECT public_id FROM memberships WHERE user_id = ?', [$owner->id]);
        $event = (string) $this->db->value('SELECT public_id FROM audit_events WHERE tenant_id = ? LIMIT 1', [$tenant->id]);
        $connection = $this->services->sesConnectionService()->create($this->operatorActor(), $tenant->publicId, ['region' => 'eu-west-1'])->publicId;
        $sessions = ['viewer' => $this->signIn($this->member($tenant, 'viewer')), 'member' => $this->signIn($this->member($tenant, 'member'))];
        $checked = 0;
        foreach ($this->services->openApi()->operations() as $op) {
            if ($op->scope === null || $op->path === '/v1/audit-events' || $op->access === 'key') {
                continue; // Every role reads the audit log; a key operation refuses every session (SmtpApiTest).
            }
            foreach ($sessions as $role => $session) {
                if (in_array($op->scope, Role::scopes($role), true)) {
                    continue;
                }
                $path = strtr($op->path, ['{tenant}' => $tenant->publicId, '{key}' => $target, '{member}' => $member, '{connection}' => $connection, '{domain}' => 'dom_00000000000000000000000000', '{suppression}' => 'sup_00000000000000000000000000', '{message}' => 'msg_00000000000000000000000000', '{event}' => $event, '{webhook}' => 'whk_00000000000000000000000000', '{delivery}' => 'whd_00000000000000000000000000', '{mail_domain}' => 'mdm_00000000000000000000000000', '{mailbox}' => 'mbx_00000000000000000000000000', '{rule}' => 'srl_00000000000000000000000000', '{held}' => 'hld_00000000000000000000000000', '{shared_mailbox}' => 'mbx_00000000000000000000000000', '{import}' => 'mim_00000000000000000000000000', '{linked_account}' => 'lnk_00000000000000000000000000']);
                $body = $op->requestSchema === null ? null : match ($op->id) {
                    'members.create' => ['email' => 'someone@example.com'],
                    'members.update' => ['role' => 'viewer'],
                    'ses_connections.create' => ['region' => 'eu-west-1'],
                    'domains.create' => ['domain' => 'refused.example', 'ses_connection_id' => $connection],
                    'domains.update' => ['mail_from_domain' => null],
                    'suppressions.create' => ['email' => 'refused@example.com'],
                    'suppressions.update' => ['note' => 'Refused'],
                    'suppressions.import' => ['csv' => "refused@example.com\n"],
                    'messages.send' => ['from' => 'refused@example.com', 'to' => ['someone@example.com'], 'subject' => 'Refused', 'text' => 'Refused'],
                    'messages.send_mime' => ['from' => 'refused@example.com', 'to' => ['someone@example.com'], 'raw' => "From: refused@example.com\r\n\r\nRefused"],
                    'messages.update' => ['tags' => ['refused' => 'yes']],
                    'webhooks.create' => ['url' => 'https://refused.example/hook', 'event_types' => ['*']],
                    'webhooks.update' => ['description' => 'Refused'],
                    'mail_domains.create' => ['domain' => 'refused.example'],
                    'mail_domains.update' => ['inbound_enabled' => false],
                    'mailboxes.create' => ['address' => 'refused@refused.example', 'password' => 'refused-password-1'],
                    'mailboxes.update' => ['state' => 'paused'],
                    'shared_mailboxes.create' => ['address' => 'refused@refused.example'],
                    'shared_mailboxes.update' => ['members' => []],
                    'shared_mailboxes.add_member' => ['mailbox' => 'refused@refused.example'],
                    'spam_policy.update' => ['tag' => 1],
                    'sender_rules.create' => ['sender' => 'refused.example', 'action' => 'block'],
                    'quarantine.release' => ['allow_sender' => false],
                    'calendar_events.answer' => ['answer' => 'declined'],
                    'calendars.import', 'address_books.import' => ['data' => "BEGIN:VCARD\r\nEND:VCARD\r\n"],
                    'mailbox_setup.profile_link' => ['device' => 'iPhone'],
                    'mailbox_imports.create' => ['source' => 'microsoft_365'],
                    'import_settings.update' => ['microsoft_365' => null],
                    'import_settings.test_app' => ['microsoft_365' => ['client_id' => '11111111-2222-3333-4444-555555555555']],
                    'domain_icons.update' => ['enabled' => true],
                    'domain_icons.remove_icons' => ['confirm' => true],
                    'calendar_copy_rules.create' => ['calendar_a' => '0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d', 'calendar_b' => '1a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d'],
                    'calendar_copy_rules.update' => ['state' => 'paused'],
                    'tenant_ai.update' => ['zero_retention' => false],
                    'tenants.mail_defaults_update' => ['quota' => ['bytes' => null]],
                    'linked_accounts.create', 'linked_accounts.check' => ['address' => 'refused@example.net', 'preset' => 'gmail', 'password' => 'refused-password'],
                    'linked_accounts.update' => ['display_name' => 'Refused'],
                    'todos.create', 'todos.update' => ['title' => 'Refused'],
                    'todos.complete' => ['subtasks' => 'leave'],
                    'todo_comments.create' => ['todo' => 'ev0f3a5c7e9b1d2f4a6c8e0b2d4f6a8c0e', 'text' => 'Refused'],
                    'todo_comments.update' => ['text' => 'Refused'],
                    'discovery.search', 'discovery.export' => ['case' => 'Refused'],
                    default => ['name' => 'Refused'],
                };
                $response = $this->httpAs($session, $op->method, $path, $body, ['If-Match' => '"v1"', 'Mailkern-Confirm' => 'x']);
                self::assertSame([403, 'missing_scope'], [$response->status, $response->data()['code'] ?? null], "$role $op->id: " . $response->body);
                $checked++;
            }
        }
        self::assertGreaterThanOrEqual(15, $checked);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM memberships WHERE role = 'owner'"), 'Refused calls change nothing.');
    }

    public function testNoKeyGetsADeleteScopeUnlessItIsAskedFor(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorSession();
        $created = $this->httpAs($op, 'POST', "/v1/tenants/{$tenant->publicId}/api-keys", ['name' => 'Defaults']);
        foreach ($created->data()['api_key']['scopes'] as $scope) {
            self::assertFalse(Scope::isDelete($scope), $scope);
        }
        $default = $this->services->openApi()->document()['components']['schemas']['ApiKeyCreate']['properties']['scopes']['description'] ?? '';
        self::assertStringContainsString('Delete scopes only when named', (string) $default);
    }
}
