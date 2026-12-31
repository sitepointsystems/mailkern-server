<?php

declare(strict_types=1);

namespace Mailkern\Tests\Mcp;

use Mailkern\Auth\InitialPassword;
use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Mcp\Server;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;

/** The MCP server: the protocol, one tool per operation, the preview-then-confirm delete, both transports. */
final class McpTest extends AppTestCase
{
    public function testInitializePingAndUnknownMethods(): void
    {
        $actor = Actor::system();
        $init = $this->rpc($actor, 'initialize', ['protocolVersion' => '2025-03-26', 'capabilities' => new \stdClass(), 'clientInfo' => ['name' => 'test', 'version' => '1']]);
        self::assertSame('2025-03-26', $init['result']['protocolVersion']);
        self::assertSame(['listChanged' => false], $init['result']['capabilities']['tools']);
        self::assertSame(Server::PROTOCOL_VERSION, $this->rpc($actor, 'initialize', ['protocolVersion' => '1999-01-01'])['result']['protocolVersion']);
        self::assertSame('{"jsonrpc":"2.0","id":1,"result":{}}', json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'ping'], $actor)));
        self::assertSame(-32601, $this->rpc($actor, 'nothing')['error']['code']);
        self::assertNull($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'method' => 'notifications/initialized'], $actor));
        self::assertSame(-32700, $this->services->mcpServer()->handleRaw('{not json', $actor)['error']['code']);
        self::assertSame(-32600, $this->services->mcpServer()->handleRaw('[{"jsonrpc":"2.0","id":1,"method":"ping"}]', $actor)['error']['code']);
        self::assertSame(-32600, $this->services->mcpServer()->handleRaw('{"id":1,"method":"ping"}', $actor)['error']['code']);
    }

    public function testEveryOperationWithAToolNameIsListedWithAnObjectSchema(): void
    {
        $tools = array_column($this->rpc(Actor::system(), 'tools/list')['result']['tools'], null, 'name');
        $expected = [];
        foreach ($this->services->openApi()->operations() as $op) {
            if ($op->mcpTool !== null) {
                $expected[] = $op->mcpTool;
            } else {
                // Previews are left out because the delete tool returns them; choosing your own
                // password belongs to a person at a sign-in page, not to an agent; view as (#334) needs the
                // operator's own browser session; an agent sends raw MIME with messages_send_mime, and smtp.submit
                // is the SMTP intake's own call (slice 11); a set-up profile link (#728) is a way in for a person's
                // own device, scanned from the screen, not something an agent hands on; a profile picture (#737) is a
                // signed-in person's own face, uploaded and shown in their browser (MCP callers are keys and operators); an
                // contact's photo (#2759) is an image for a program that syncs contacts; an
                // eDiscovery export (M8.4) is a ZIP streamed to a person or a program, not to a model (the owner's yes of 2026-12-15).
                self::assertTrue(str_ends_with($op->id, 'permanent_delete_preview') || in_array($op->id, ['me.choose_password', 'feedback.ses', 'users.view_as', 'me.view_as_end', 'smtp.submit', 'mailbox_setup.profile_link', 'me.picture.get', 'me.picture.image', 'me.picture.put', 'me.picture.delete', 'contacts.photo', 'discovery.export', 'domain_icons.update', 'domain_icons.key_delete', 'domain_icons.remove_icons', 'platform_domain_icons.update', 'platform_domain_icons.key_delete', 'tenant_ai.update', 'tenant_ai.key_delete', 'tenant_ai.models', 'platform_ai.update', 'platform_ai.key_delete', 'platform_ai.models'], true), "$op->id is left out of the tools.");
            }
        }
        sort($expected);
        $names = array_keys($tools);
        sort($names);
        self::assertSame($expected, $names);
        foreach ($tools as $name => $tool) {
            self::assertSame('object', $tool['inputSchema']['type'], $name);
            self::assertFalse($tool['inputSchema']['additionalProperties'], $name);
            self::assertNotSame('', $tool['description']);
        }
        self::assertContains('version', $tools['tenants_update']['inputSchema']['required']);
        self::assertArrayHasKey('confirm_token', $tools['api_keys_delete_permanently']['inputSchema']['properties']);
        self::assertNotContains('confirm_token', $tools['api_keys_delete_permanently']['inputSchema']['required']);
    }

    public function testToolsDoFullCrudAndAPermanentDeleteNeedsTwoCalls(): void
    {
        $op = $this->operatorActor();
        $created = $this->tool($op, 'tenants_create', ['name' => 'Via MCP']);
        self::assertFalse($created['isError'], json_encode($created));
        $id = $created['structuredContent']['id'];
        self::assertSame($created['structuredContent'], json_decode($created['content'][0]['text'], true));

        self::assertSame('Via MCP', $this->tool($op, 'tenants_get', ['tenant' => $id])['structuredContent']['name']);
        self::assertSame([$id], array_column($this->tool($op, 'tenants_list', ['limit' => 5])['structuredContent']['data'], 'id'));

        $stale = $this->tool($op, 'tenants_update', ['tenant' => $id, 'version' => 3, 'name' => 'x']);
        self::assertTrue($stale['isError']);
        self::assertSame('version_mismatch', $stale['structuredContent']['code']);
        self::assertSame(2, $this->tool($op, 'tenants_update', ['tenant' => $id, 'version' => 1, 'name' => 'Renamed'])['structuredContent']['version']);

        self::assertNotNull($this->tool($op, 'tenants_delete', ['tenant' => $id])['structuredContent']['deleted_at']);
        self::assertNull($this->tool($op, 'tenants_restore', ['tenant' => $id])['structuredContent']['deleted_at']);
        $this->tool($op, 'tenants_delete', ['tenant' => $id]);

        $preview = $this->tool($op, 'tenants_delete_permanently', ['tenant' => $id]);
        self::assertFalse($preview['isError']);
        self::assertArrayHasKey('will_delete', $preview['structuredContent']);
        self::assertNotNull($this->db->value('SELECT id FROM tenants WHERE public_id = ?', [$id]), 'The first call changes nothing.');

        $done = $this->tool($op, 'tenants_delete_permanently', ['tenant' => $id, 'confirm_token' => $preview['structuredContent']['confirm_token']]);
        self::assertFalse($done['isError'], json_encode($done));
        self::assertSame(['status' => 204], $done['structuredContent']);
        self::assertNull($this->db->value('SELECT id FROM tenants WHERE public_id = ?', [$id]));
    }

    public function testAnOwnerManagesMembersThroughTheToolsWithTheSameRules(): void
    {
        $tenant = $this->tenant();
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $this->plainUser('pat@example.com');
        $t = $tenant->publicId;

        $created = $this->tool($owner, 'members_create', ['tenant' => $t, 'email' => 'pat@example.com', 'role' => 'viewer']);
        self::assertFalse($created['isError'], json_encode($created));
        $id = $created['structuredContent']['id'];
        self::assertSame('viewer', $this->tool($owner, 'members_get', ['tenant' => $t, 'member' => $id])['structuredContent']['role']);
        self::assertCount(2, $this->tool($owner, 'members_list', ['tenant' => $t])['structuredContent']['data']);
        self::assertSame('member', $this->tool($owner, 'members_update', ['tenant' => $t, 'member' => $id, 'version' => 1, 'role' => 'member'])['structuredContent']['role']);

        $own = (string) $this->db->value("SELECT public_id FROM memberships WHERE role = 'owner'");
        self::assertSame('last_owner', $this->tool($owner, 'members_delete', ['tenant' => $t, 'member' => $own])['structuredContent']['code']);

        self::assertNotNull($this->tool($owner, 'members_delete', ['tenant' => $t, 'member' => $id])['structuredContent']['deleted_at']);
        self::assertNull($this->tool($owner, 'members_restore', ['tenant' => $t, 'member' => $id])['structuredContent']['deleted_at']);
        $this->tool($owner, 'members_delete', ['tenant' => $t, 'member' => $id]);
        $preview = $this->tool($owner, 'members_delete_permanently', ['tenant' => $t, 'member' => $id]);
        self::assertSame(['type' => 'membership', 'id' => $id, 'name' => 'pat@example.com'], $preview['structuredContent']['resource']);
        $done = $this->tool($owner, 'members_delete_permanently', ['tenant' => $t, 'member' => $id, 'confirm_token' => $preview['structuredContent']['confirm_token']]);
        self::assertSame(['status' => 204], $done['structuredContent']);

        $viewer = $this->actorFor($this->member($tenant, 'viewer'));
        self::assertFalse($this->tool($viewer, 'members_list', ['tenant' => $t])['isError']);
        self::assertSame('missing_scope', $this->tool($viewer, 'members_create', ['tenant' => $t, 'email' => 'owner@example.com'])['structuredContent']['code']);
        self::assertSame('missing_scope', $this->tool($viewer, 'api_keys_create', ['tenant' => $t, 'name' => 'x'])['structuredContent']['code']);
    }

    /** Sending through the tools: the Idempotency-Key header is the idempotency_key argument; cancel, hide and erase work as over HTTP. */
    public function testAnOwnerSendsAndManagesMessagesThroughTheTools(): void
    {
        $tenant = $this->tenant();
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $this->services->useSesApis(RecordingSesClient::scripted());
        $this->services->useDnsResolver(FakeDnsResolver::scripted());
        $connection = $this->services->sesConnectionService()->create($this->operatorActor(), $tenant->publicId, ['region' => 'eu-west-1', 'access_key_id' => 'AK' . 'IA' . 'PRODMCPTOOLS0001', 'secret_access_key' => 'mcp-secret-access-key'])->publicId;
        $this->services->domainService()->create($owner, $tenant->publicId, ['domain' => 'mcp-published.example', 'ses_connection_id' => $connection]);
        $t = $tenant->publicId;

        $tools = array_column($this->rpc(Actor::system(), 'tools/list')['result']['tools'], null, 'name');
        self::assertArrayHasKey('idempotency_key', $tools['messages_send']['inputSchema']['properties']);
        self::assertArrayHasKey('idempotency_key', $tools['messages_send_mime']['inputSchema']['properties']);
        self::assertNotContains('idempotency_key', $tools['messages_send']['inputSchema']['required'] ?? []);
        self::assertArrayNotHasKey('idempotency_key', $tools['messages_update']['inputSchema']['properties']);

        $args = ['tenant' => $t, 'from' => 'news@mcp-published.example', 'to' => ['reader@example.org'], 'subject' => 'Via MCP', 'text' => 'Hello', 'idempotency_key' => 'mcp-1'];
        $sent = $this->tool($owner, 'messages_send', $args);
        self::assertFalse($sent['isError'], json_encode($sent));
        self::assertSame(['submission', true], [$sent['structuredContent']['object'], $sent['structuredContent']['created']]);
        $again = $this->tool($owner, 'messages_send', $args);
        self::assertSame([$sent['structuredContent']['id'], false], [$again['structuredContent']['id'], $again['structuredContent']['created']]);
        $id = $sent['structuredContent']['messages'][0]['id'];

        self::assertSame('queued', $this->tool($owner, 'messages_get', ['tenant' => $t, 'message' => $id])['structuredContent']['state']);
        self::assertSame(['queued'], array_column($this->tool($owner, 'messages_timeline', ['tenant' => $t, 'message' => $id])['structuredContent']['data'], 'type'));
        self::assertSame(['tag' => 'x'], $this->tool($owner, 'messages_update', ['tenant' => $t, 'message' => $id, 'version' => 1, 'tags' => ['tag' => 'x']])['structuredContent']['tags']);
        self::assertSame('in_flight', $this->tool($owner, 'messages_delete', ['tenant' => $t, 'message' => $id])['structuredContent']['code']);
        self::assertSame('cancelled', $this->tool($owner, 'messages_cancel', ['tenant' => $t, 'message' => $id])['structuredContent']['state']);
        self::assertNotNull($this->tool($owner, 'messages_delete', ['tenant' => $t, 'message' => $id])['structuredContent']['deleted_at']);
        self::assertNull($this->tool($owner, 'messages_restore', ['tenant' => $t, 'message' => $id])['structuredContent']['deleted_at']);
        $this->tool($owner, 'messages_delete', ['tenant' => $t, 'message' => $id]);
        $preview = $this->tool($owner, 'messages_delete_permanently', ['tenant' => $t, 'message' => $id]);
        self::assertSame(['type' => 'message', 'id' => $id, 'name' => 'reader@example.org'], $preview['structuredContent']['resource']);
        self::assertSame(['status' => 204], $this->tool($owner, 'messages_delete_permanently', ['tenant' => $t, 'message' => $id, 'confirm_token' => $preview['structuredContent']['confirm_token']])['structuredContent']);
        self::assertSame([], $this->tool($owner, 'messages_list', ['tenant' => $t, 'state' => 'all'])['structuredContent']['data']);

        $raw = $this->tool($owner, 'messages_send_mime', ['tenant' => $t, 'from' => 'news@mcp-published.example', 'to' => ['reader@example.org'], 'raw' => "From: news@mcp-published.example\r\nSubject: Raw via MCP\r\n\r\nHello"]);
        self::assertSame('Raw via MCP', $raw['structuredContent']['messages'][0]['subject'], json_encode($raw));
        $viewer = $this->actorFor($this->member($tenant, 'viewer'));
        self::assertSame('missing_scope', $this->tool($viewer, 'messages_send', ['idempotency_key' => 'mcp-2'] + $args)['structuredContent']['code']);
    }

    public function testAnOwnerConnectsAndChecksSesThroughTheToolsAndTheSecretStaysOut(): void
    {
        $aws = new RecordingSesClient();
        $this->services->useSesApis($aws);
        $tenant = $this->tenant();
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $t = $tenant->publicId;
        $secret = 'Mcp+Tool/Secret+Access+Key+0007';

        $tools = array_column($this->rpc(Actor::system(), 'tools/list')['result']['tools'], null, 'name');
        self::assertSame(['tenant', 'region'], $tools['ses_connections_create']['inputSchema']['required'] ?? null, json_encode($tools['ses_connections_create']['inputSchema']));
        self::assertArrayHasKey('secret_access_key', $tools['ses_connections_create']['inputSchema']['properties']);
        self::assertSame(['tenant', 'connection'], $tools['ses_connections_check']['inputSchema']['required']);

        $aws->expectWorkingKey(sandbox: false);
        $created = $this->tool($owner, 'ses_connections_create', ['tenant' => $t, 'region' => 'eu-west-1', 'access_key_id' => 'AKIAIOSFODNN7EXAMPLE', 'secret_access_key' => $secret]);
        self::assertFalse($created['isError'], json_encode($created));
        self::assertSame(['ready', true], [$created['structuredContent']['state'], $created['structuredContent']['has_secret']]);
        $id = $created['structuredContent']['id'];
        self::assertStringNotContainsString($secret, json_encode($created) ?: '');

        $aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::error('InvalidClientTokenId', 403, 'invalid'));
        $checked = $this->tool($owner, 'ses_connections_check', ['tenant' => $t, 'connection' => $id]);
        self::assertSame('credentials_invalid', $checked['structuredContent']['state'], json_encode($checked));
        self::assertSame('Paused', $this->tool($owner, 'ses_connections_update', ['tenant' => $t, 'connection' => $id, 'version' => 1, 'name' => 'Paused', 'paused' => true])['structuredContent']['name']);
        self::assertCount(1, $this->tool($owner, 'ses_connections_list', ['tenant' => $t])['structuredContent']['data']);
        self::assertSame('paused', $this->tool($owner, 'ses_connections_get', ['tenant' => $t, 'connection' => $id])['structuredContent']['state']);

        self::assertNotNull($this->tool($owner, 'ses_connections_delete', ['tenant' => $t, 'connection' => $id])['structuredContent']['deleted_at']);
        self::assertNull($this->tool($owner, 'ses_connections_restore', ['tenant' => $t, 'connection' => $id])['structuredContent']['deleted_at']);
        $this->tool($owner, 'ses_connections_delete', ['tenant' => $t, 'connection' => $id]);
        $preview = $this->tool($owner, 'ses_connections_delete_permanently', ['tenant' => $t, 'connection' => $id]);
        self::assertSame(['type' => 'ses_connection', 'id' => $id, 'name' => 'Paused'], $preview['structuredContent']['resource']);
        $done = $this->tool($owner, 'ses_connections_delete_permanently', ['tenant' => $t, 'connection' => $id, 'confirm_token' => $preview['structuredContent']['confirm_token']]);
        self::assertSame(['status' => 204], $done['structuredContent']);

        $viewer = $this->actorFor($this->member($tenant, 'viewer'));
        self::assertFalse($this->tool($viewer, 'ses_connections_list', ['tenant' => $t])['isError']);
        self::assertSame('missing_scope', $this->tool($viewer, 'ses_connections_create', ['tenant' => $t, 'region' => 'eu-west-1'])['structuredContent']['code']);
        self::assertSame([], $aws->pending());
    }

    public function testAnOwnerAddsChecksAndErasesASendingDomainThroughTheTools(): void
    {
        $aws = new RecordingSesClient();
        $dns = new FakeDnsResolver();
        $this->services->useSesApis($aws);
        $this->services->useDnsResolver($dns);
        $tenant = $this->tenant();
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $t = $tenant->publicId;

        $tools = array_column($this->rpc(Actor::system(), 'tools/list')['result']['tools'], null, 'name');
        foreach (['domains_list', 'domains_create', 'domains_get', 'domains_update', 'domains_delete', 'domains_restore', 'domains_check', 'domains_delete_permanently'] as $tool) {
            self::assertArrayHasKey($tool, $tools);
        }
        self::assertArrayNotHasKey('domains_permanent_delete_preview', $tools, 'The preview is the first call of delete_permanently.');
        self::assertSame(['tenant', 'domain', 'ses_connection_id'], $tools['domains_create']['inputSchema']['required'] ?? null, json_encode($tools['domains_create']['inputSchema']));
        self::assertStringContainsString('DNS records to publish', $tools['domains_create']['description']);

        $aws->expectWorkingKey();
        $connection = $this->tool($owner, 'ses_connections_create', ['tenant' => $t, 'region' => 'eu-west-1', 'access_key_id' => 'AKIAIOSFODNN7EXAMPLE', 'secret_access_key' => 'Mcp+Tool/Secret+Access+Key+0007'])['structuredContent']['id'];
        $aws->expectNewIdentity('example.com');
        $created = $this->tool($owner, 'domains_create', ['tenant' => $t, 'domain' => 'example.com', 'ses_connection_id' => $connection]);
        self::assertFalse($created['isError'], json_encode($created));
        self::assertSame('verifying', $created['structuredContent']['state']);
        self::assertCount(6, $created['structuredContent']['records']);
        $id = $created['structuredContent']['id'];

        $dns->publishDomain('example.com');
        $aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::identity('example.com', 'SUCCESS', null, 'mail.example.com', 'SUCCESS'));
        self::assertSame('verified', $this->tool($owner, 'domains_check', ['tenant' => $t, 'domain' => $id])['structuredContent']['state']);
        self::assertCount(1, $this->tool($owner, 'domains_list', ['tenant' => $t])['structuredContent']['data']);
        self::assertSame('example.com', $this->tool($owner, 'domains_get', ['tenant' => $t, 'domain' => $id])['structuredContent']['domain']);
        $aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::identity('example.com', 'SUCCESS', null, 'mail.example.com', 'SUCCESS'));
        $aws->expect(SesApi::SES, 'PutEmailIdentityMailFromAttributes', []);
        self::assertNull($this->tool($owner, 'domains_update', ['tenant' => $t, 'domain' => $id, 'version' => 1, 'mail_from_domain' => null])['structuredContent']['mail_from_domain']);

        self::assertNotNull($this->tool($owner, 'domains_delete', ['tenant' => $t, 'domain' => $id])['structuredContent']['deleted_at']);
        self::assertNull($this->tool($owner, 'domains_restore', ['tenant' => $t, 'domain' => $id])['structuredContent']['deleted_at']);
        $this->tool($owner, 'domains_delete', ['tenant' => $t, 'domain' => $id]);
        $preview = $this->tool($owner, 'domains_delete_permanently', ['tenant' => $t, 'domain' => $id]);
        self::assertSame(['type' => 'domain', 'id' => $id, 'name' => 'example.com'], $preview['structuredContent']['resource']);
        $done = $this->tool($owner, 'domains_delete_permanently', ['tenant' => $t, 'domain' => $id, 'confirm_token' => $preview['structuredContent']['confirm_token']]);
        self::assertSame(['status' => 204], $done['structuredContent']);

        $viewer = $this->actorFor($this->member($tenant, 'viewer'));
        self::assertFalse($this->tool($viewer, 'domains_list', ['tenant' => $t])['isError']);
        self::assertSame('missing_scope', $this->tool($viewer, 'domains_create', ['tenant' => $t, 'domain' => 'example.org', 'ses_connection_id' => $connection])['structuredContent']['code']);
        self::assertSame([], $aws->pending());
    }

    public function testAnOwnerSuppressesImportsExportsAndErasesAddressesThroughTheTools(): void
    {
        $tenant = $this->tenant();
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $t = $tenant->publicId;

        $tools = array_column($this->rpc(Actor::system(), 'tools/list')['result']['tools'], null, 'name');
        foreach (['suppressions_list', 'suppressions_create', 'suppressions_get', 'suppressions_update', 'suppressions_delete', 'suppressions_restore', 'suppressions_delete_permanently', 'suppressions_import', 'suppressions_export'] as $tool) {
            self::assertArrayHasKey($tool, $tools);
        }
        self::assertArrayNotHasKey('suppressions_permanent_delete_preview', $tools);
        self::assertSame(['tenant', 'email'], $tools['suppressions_create']['inputSchema']['required']);
        self::assertSame(['complained', 'hard_bounced', 'soft_bounced', 'invalid', 'unsubscribed', 'manual'], $tools['suppressions_create']['inputSchema']['properties']['reason']['enum'], 'The reason\'s schema is inlined for the agent.');
        self::assertArrayNotHasKey('source', $tools['suppressions_create']['inputSchema']['properties']);
        self::assertSame(['tenant', 'csv'], $tools['suppressions_import']['inputSchema']['required']);

        $created = $this->tool($owner, 'suppressions_create', ['tenant' => $t, 'email' => 'Pat@Example.com', 'reason' => 'unsubscribed']);
        self::assertFalse($created['isError'], json_encode($created));
        $id = $created['structuredContent']['id'];
        self::assertSame(['pat@example.com', 'manual'], [$created['structuredContent']['email'], $created['structuredContent']['source']]);
        self::assertSame('taken', $this->tool($owner, 'suppressions_create', ['tenant' => $t, 'email' => 'pat@example.com'])['structuredContent']['errors'][0]['code']);
        self::assertSame('Asked twice', $this->tool($owner, 'suppressions_update', ['tenant' => $t, 'suppression' => $id, 'version' => 1, 'note' => 'Asked twice'])['structuredContent']['note']);
        self::assertSame([$id], array_column($this->tool($owner, 'suppressions_list', ['tenant' => $t, 'q' => 'pat@example.com'])['structuredContent']['data'], 'id'));
        self::assertSame('pat@example.com', $this->tool($owner, 'suppressions_get', ['tenant' => $t, 'suppression' => $id])['structuredContent']['email']);

        $imported = $this->tool($owner, 'suppressions_import', ['tenant' => $t, 'csv' => "sam@example.com\nnope\n", 'reason' => 'invalid']);
        self::assertSame([1, 0, 1], [$imported['structuredContent']['added'], $imported['structuredContent']['already_suppressed'], count($imported['structuredContent']['skipped'])]);
        $export = $this->tool($owner, 'suppressions_export', ['tenant' => $t]);
        self::assertSame(2, $export['structuredContent']['count']);
        self::assertStringContainsString("\nsam@example.com,invalid,import,,", $export['structuredContent']['csv']);

        self::assertFalse($this->tool($owner, 'suppressions_delete', ['tenant' => $t, 'suppression' => $id])['structuredContent']['active']);
        self::assertTrue($this->tool($owner, 'suppressions_restore', ['tenant' => $t, 'suppression' => $id])['structuredContent']['active']);
        $this->tool($owner, 'suppressions_delete', ['tenant' => $t, 'suppression' => $id]);
        $preview = $this->tool($owner, 'suppressions_delete_permanently', ['tenant' => $t, 'suppression' => $id]);
        self::assertSame(['type' => 'suppression', 'id' => $id, 'name' => 'pat@example.com'], $preview['structuredContent']['resource']);
        self::assertNotNull($this->db->value('SELECT id FROM suppressions WHERE public_id = ?', [$id]), 'The first call changes nothing.');
        $done = $this->tool($owner, 'suppressions_delete_permanently', ['tenant' => $t, 'suppression' => $id, 'confirm_token' => $preview['structuredContent']['confirm_token']]);
        self::assertSame(['status' => 204], $done['structuredContent']);
        self::assertNull($this->db->value('SELECT id FROM suppressions WHERE public_id = ?', [$id]));

        $viewer = $this->actorFor($this->member($tenant, 'viewer'));
        self::assertFalse($this->tool($viewer, 'suppressions_export', ['tenant' => $t])['isError']);
        self::assertSame('missing_scope', $this->tool($viewer, 'suppressions_create', ['tenant' => $t, 'email' => 'x@example.com'])['structuredContent']['code']);
        $member = $this->actorFor($this->member($tenant, 'member'));
        self::assertFalse($this->tool($member, 'suppressions_create', ['tenant' => $t, 'email' => 'by.member@example.com'])['isError'], 'Members suppress.');
        $memberRow = (string) $this->db->value("SELECT public_id FROM suppressions WHERE source = 'manual' ORDER BY id DESC LIMIT 1");
        self::assertSame('missing_scope', $this->tool($member, 'suppressions_delete', ['tenant' => $t, 'suppression' => $memberRow])['structuredContent']['code'], 'Releasing is for owners.');
    }

    public function testAddingAnUnknownAddressThroughTheToolsCreatesTheAccountAndReturnsTheInitialPasswordOnce(): void
    {
        $tenant = $this->tenant();
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $t = $tenant->publicId;

        $tools = array_column($this->rpc(Actor::system(), 'tools/list')['result']['tools'], null, 'name');
        self::assertArrayHasKey('name', $tools['members_create']['inputSchema']['properties']);
        self::assertStringContainsString('initial_password', $tools['members_create']['description']);
        self::assertStringContainsString('shown only in this answer', $tools['members_create']['description']);
        self::assertSame(['tenant', 'member'], $tools['members_initial_password']['inputSchema']['required']);
        self::assertArrayNotHasKey('members_set_password_link', $tools, 'the link tool is gone');
        self::assertArrayNotHasKey('me_choose_password', $tools, 'choosing a password is for people signed in to the UI, not a tool');

        $missing = $this->tool($owner, 'members_create', ['tenant' => $t, 'email' => 'nia@example.com']);
        self::assertSame(['validation_failed', '/name'], [$missing['structuredContent']['code'], $missing['structuredContent']['errors'][0]['pointer']]);

        $created = $this->tool($owner, 'members_create', ['tenant' => $t, 'email' => 'nia@example.com', 'name' => 'Nia New']);
        self::assertFalse($created['isError'], json_encode($created));
        self::assertTrue($created['structuredContent']['invited']);
        $password = $created['structuredContent']['initial_password'];
        self::assertMatchesRegularExpression(InitialPassword::PATTERN, $password);
        $id = $created['structuredContent']['id'];
        self::assertArrayNotHasKey('initial_password', $this->tool($owner, 'members_get', ['tenant' => $t, 'member' => $id])['structuredContent']);

        $again = $this->tool($owner, 'members_initial_password', ['tenant' => $t, 'member' => $id]);
        self::assertFalse($again['isError'], json_encode($again));
        self::assertNotSame($password, $again['structuredContent']['initial_password']);
        self::assertTrue($this->services->sessionAuth()->signIn('nia@example.com', $again['structuredContent']['initial_password'], '10.0.0.9', 'test')['user']->mustChangePassword);

        $this->plainUser('pat@example.com');
        $pat = $this->tool($owner, 'members_create', ['tenant' => $t, 'email' => 'pat@example.com']);
        self::assertArrayNotHasKey('initial_password', $pat['structuredContent']);
        self::assertSame('account_in_use', $this->tool($owner, 'members_initial_password', ['tenant' => $t, 'member' => $pat['structuredContent']['id']])['structuredContent']['code']);
    }

    public function testOperatorsReadAndReplayRawEventsThroughTheToolsAndNothingEditsThem(): void
    {
        $tenant = $this->tenant();
        $this->db->insert('provider_raw_events', [
            'public_id' => 'raw_01M8XWD5G0CKY98FJ243S5H2R9', 'tenant_id' => $tenant->id, 'checksum' => hash('sha256', 'mailkern-test'),
            'sns_message_id' => 'mailkern-test-sns', 'sns_type' => 'SubscriptionConfirmation', 'topic_arn' => 'arn:aws:sns:eu-west-1:123456789012:mailkern-test',
            'payload_encrypted' => $this->services->encryptor()->encrypt('{"Type":"SubscriptionConfirmation"}', 'raw_01M8XWD5G0CKY98FJ243S5H2R9'),
            'size_bytes' => 35, 'state' => 'processed', 'received_at' => $this->db->now(),
        ]);
        $tools = array_column($this->rpc(Actor::system(), 'tools/list')['result']['tools'], null, 'name');
        $rawTools = array_values(array_filter(array_keys($tools), static fn (string $n): bool => str_starts_with($n, 'raw_events_')));
        sort($rawTools);
        self::assertSame(['raw_events_get', 'raw_events_list', 'raw_events_replay'], $rawTools, 'list, get and replay only: no edit, no delete');

        $op = $this->operatorActor();
        $list = $this->tool($op, 'raw_events_list', ['state' => 'processed']);
        self::assertFalse($list['isError']);
        self::assertSame(['raw_01M8XWD5G0CKY98FJ243S5H2R9'], array_column($list['structuredContent']['data'], 'id'));
        $got = $this->tool($op, 'raw_events_get', ['event' => 'raw_01M8XWD5G0CKY98FJ243S5H2R9']);
        self::assertSame('{"Type":"SubscriptionConfirmation"}', $got['structuredContent']['payload']);
        self::assertSame('not_replayable', $this->tool($op, 'raw_events_replay', ['event' => 'raw_01M8XWD5G0CKY98FJ243S5H2R9'])['structuredContent']['code']);

        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $key = $this->key($tenant)['actor'];
        foreach ([$owner, $key] as $who) {
            self::assertSame('operator_required', $this->tool($who, 'raw_events_list', [])['structuredContent']['code']);
            self::assertSame('operator_required', $this->tool($who, 'raw_events_get', ['event' => 'raw_01M8XWD5G0CKY98FJ243S5H2R9'])['structuredContent']['code']);
        }
    }

    public function testArgumentsAreCheckedAndRefusalsAreToolErrors(): void
    {
        $op = $this->operatorActor();
        $unknown = $this->tool($op, 'tenants_create', ['name' => 'x', 'colour' => 'red']);
        self::assertSame('unknown_argument', $unknown['structuredContent']['errors'][0]['code']);
        $missing = $this->tool($op, 'tenants_get', []);
        self::assertSame('required', $missing['structuredContent']['errors'][0]['code']);
        $invalid = $this->tool($op, 'tenants_create', ['name' => '']);
        self::assertTrue($invalid['isError']);
        self::assertSame(422, $invalid['structuredContent']['status']);
        self::assertSame(-32602, $this->rpc($op, 'tools/call', ['name' => 'no_such_tool'])['error']['code']);
        self::assertSame(-32602, $this->rpc($op, 'tools/call', ['name' => 'me_get', 'arguments' => [1, 2]])['error']['code']);
    }

    public function testAKeysToolsReachOnlyItsTenantAndItsScopes(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $key = $this->key($mine, [Scope::API_KEYS_READ])['actor'];
        $theirKey = $this->key($theirs)['id'];

        self::assertFalse($this->tool($key, 'api_keys_list', ['tenant' => $mine->publicId])['isError']);
        self::assertSame(404, $this->tool($key, 'api_keys_list', ['tenant' => $theirs->publicId])['structuredContent']['status']);
        self::assertSame(404, $this->tool($key, 'api_keys_get', ['tenant' => $theirs->publicId, 'key' => $theirKey])['structuredContent']['status']);
        self::assertSame('missing_scope', $this->tool($key, 'api_keys_create', ['tenant' => $mine->publicId, 'name' => 'x'])['structuredContent']['code']);
        self::assertSame('operator_required', $this->tool($key, 'tenants_list', [])['structuredContent']['code']);
        self::assertSame('missing_scope', $this->tool($key, 'api_keys_delete_permanently', ['tenant' => $mine->publicId, 'key' => $theirKey])['structuredContent']['code']);
        self::assertSame('api_key', $this->tool($key, 'me_get', [])['structuredContent']['actor_type']);
    }

    /** Slice 11: an agent holding a key checks whether it may submit by SMTP, and for which tenant. */
    public function testAKeyChecksItsSmtpSignInThroughTheTool(): void
    {
        $tenant = $this->tenant('Mine');
        $smtp = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');
        $answer = $this->tool($smtp['actor'], 'smtp_auth', []);
        self::assertFalse($answer['isError']);
        self::assertSame(['smtp_auth', $tenant->publicId, $smtp['id'], null], [$answer['structuredContent']['object'], $answer['structuredContent']['tenant_id'], $answer['structuredContent']['api_key_id'], $answer['structuredContent']['domains']]);

        self::assertSame('missing_scope', $this->tool($this->key($tenant, [Scope::MESSAGES_WRITE])['actor'], 'smtp_auth', [])['structuredContent']['code']);
        self::assertSame('api_key_required', $this->tool($this->operatorActor(), 'smtp_auth', [])['structuredContent']['code']);
        $description = array_column($this->rpc(Actor::system(), 'tools/list')['result']['tools'], 'description', 'name')['smtp_auth'];
        self::assertStringContainsString('An API key only, with the scope smtp:send.', $description);
    }

    public function testTheHttpTransportAuthenticatesAndAnswers(): void
    {
        $tenant = $this->tenant();
        $key = $this->key($tenant);
        $message = ['jsonrpc' => '2.0', 'id' => 7, 'method' => 'tools/call', 'params' => ['name' => 'me_get', 'arguments' => new \stdClass()]];

        $answer = $this->http('POST', '/mcp', $key['secret'], $message);
        self::assertSame(200, $answer->status, $answer->body);
        self::assertSame(7, $answer->data()['id']);
        self::assertSame($tenant->publicId, $answer->data()['result']['structuredContent']['tenant']['id']);

        $anonymous = $this->http('POST', '/mcp', null, $message);
        self::assertSame(401, $anonymous->status);
        self::assertSame('Bearer', $anonymous->headers['WWW-Authenticate']);
        self::assertSame(415, $this->http('POST', '/mcp', $key['secret'], 'x', ['Content-Type' => 'text/plain'])->status);
        self::assertSame(202, $this->http('POST', '/mcp', $key['secret'], ['jsonrpc' => '2.0', 'method' => 'notifications/initialized'])->status);
        self::assertSame(405, $this->http('GET', '/mcp', $key['secret'])->status);

        $session = $this->operatorSession();
        self::assertSame(200, $this->httpAs($session, 'POST', '/mcp', $message)->status);
        self::assertSame(403, $this->httpAs(['token' => $session['token'], 'csrf' => 'forged'], 'POST', '/mcp', $message)->status);
    }

    public function testTheStdioTransportActsAsTheNamedOperator(): void
    {
        $operator = $this->operator('cli@example.com');
        $input = json_encode(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'tenants_create', 'arguments' => ['name' => 'From the shell']]]) . "\n"
            . json_encode(['jsonrpc' => '2.0', 'method' => 'notifications/initialized']) . "\n"
            . json_encode(['jsonrpc' => '2.0', 'id' => 2, 'method' => 'ping']) . "\n";
        [$out, $err, $exit] = $this->runMcp(['--as=CLI@example.com'], $input);
        self::assertSame(0, $exit, $err);
        $lines = array_values(array_filter(explode("\n", $out)));
        self::assertCount(2, $lines, 'One answer per request, none for the notification.');
        $first = json_decode($lines[0], true);
        self::assertFalse($first['result']['isError']);
        self::assertSame('cli@example.com (command line)', $first['result']['structuredContent']['created_by']);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'tenant.created' AND actor_type = 'user' AND actor_id = ?", [$operator->id]));

        $this->plainUser('plain@example.com');
        [, $err, $exit] = $this->runMcp(['--as=plain@example.com'], '');
        self::assertSame(1, $exit);
        self::assertStringContainsString('not an active platform operator', $err);
        self::assertSame(2, $this->runMcp([], '')[2]);
    }

    /** @return array<string, mixed> */
    private function rpc(Actor $actor, string $method, array $params = []): array
    {
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => $method, 'params' => $params], $actor);
        self::assertIsArray($answer);
        return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true, 64, JSON_THROW_ON_ERROR);
    }

    /** @return array<string, mixed> */
    private function tool(Actor $actor, string $name, array $arguments): array
    {
        $answer = $this->rpc($actor, 'tools/call', ['name' => $name, 'arguments' => $arguments]);
        self::assertArrayHasKey('result', $answer, json_encode($answer));
        return $answer['result'];
    }

    /** @return array{0: string, 1: string, 2: int} */
    private function runMcp(array $args, string $stdin): array
    {
        $process = proc_open(array_merge([PHP_BINARY, dirname(__DIR__, 2) . '/bin/mcp'], $args), [0 => ['pipe', 'r'], 1 => ['pipe', 'w'], 2 => ['pipe', 'w']], $pipes, null, getenv());
        self::assertIsResource($process);
        fwrite($pipes[0], $stdin);
        fclose($pipes[0]);
        $out = (string) stream_get_contents($pipes[1]);
        $err = (string) stream_get_contents($pipes[2]);
        fclose($pipes[1]);
        fclose($pipes[2]);
        return [$out, $err, proc_close($process)];
    }
}
