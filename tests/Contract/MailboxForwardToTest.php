<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Http\Request;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\InternalApi;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The outside address a mailbox forwards to and the operators' list of allowed domains (work item #1754, slice S2 of the
 * plan #1718): over the API and MCP, and what the mail server is told, each answer checked against its contract.
 */
final class MailboxForwardToTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string MAILBOX_PASSWORD = 'mailkern-mailbox-password';
    private const string DOMAINS = '/v1/platform/forward-domains';

    private Tenant $tenant;
    private string $secret;
    private string $mailbox;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $this->tenant = $this->tenant('Forward Co');
        $this->secret = $this->key($this->tenant, Scope::ALL, 'Mail key')['secret'];
        $this->services->mailDomainService()->create($this->operatorActor(), $this->tenant->publicId, ['domain' => 'mail.example.com']);
        $this->mailbox = $this->services->mailboxService()->create($this->operatorActor(), $this->tenant->publicId,
            ['address' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'aliases' => ['hello@mail.example.com']])->publicId;
    }

    private function allow(string $domain): string
    {
        return (string) $this->services->forwardDomainService()->create($this->operatorActor(), ['domain' => $domain])['id'];
    }

    private function path(string $kind = 'mailboxes', ?string $id = null): string
    {
        return "/v1/tenants/{$this->tenant->publicId}/$kind/" . ($id ?? $this->mailbox);
    }

    /** @param array<string, mixed> $input */
    private function patch(array $input, ?string $path = null): \Mailkern\Http\Response
    {
        $path ??= $this->path();
        $version = (int) $this->http('GET', $path, $this->secret)->data()['version'];
        return $this->http('PATCH', $path, $this->secret, $input, ['If-Match' => "\"v$version\""]);
    }

    private function save(?string $address): void
    {
        $r = $this->patch(['forward_to' => $address]);
        self::assertSame(200, $r->status, $r->body);
        $this->assertMatchesResponseSchema('mailboxes.update', 200, $r->data());
        self::assertSame($address, $r->data()['forward_to']);
    }

    /** The forward_to of the internal answer about an address; "absent" when the answer has no such field. */
    private function told(string $address = 'one@mail.example.com'): string
    {
        $r = $this->services->httpKernel()->handle(new Request('GET', '/internal/v1/recipients/' . rawurlencode($address), 'int-' . bin2hex(random_bytes(4)),
            ['authorization' => 'Bearer ' . self::TOKEN], [], '', [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
        self::assertSame(200, $r->status, $r->body);
        $op = (new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml'))->operation('internalRecipient');
        self::assertSame([], (new SchemaValidator())->errors(json_decode($r->body, false, 512, JSON_THROW_ON_ERROR), $op->responses['200'] ?? []), $r->body);
        return array_key_exists('forward_to', $r->data()) ? (string) $r->data()['forward_to'] : 'absent';
    }

    public function testTheInternalAnswerCarriesTheAddressOnlyWhileItsDomainIsAllowed(): void
    {
        self::assertSame('absent', $this->told());
        $id = $this->allow('in.example.com');
        self::assertSame('absent', $this->told(), 'an allowed domain alone forwards nothing');
        $this->save('Ticket+7@in.example.com');
        self::assertSame('Ticket+7@in.example.com', $this->told());
        self::assertSame('Ticket+7@in.example.com', $this->told('hello@mail.example.com'), 'an alias uses its mailbox\'s');

        // removed: out of the answer at once, still saved; added back: there again
        self::assertSame(204, $this->httpAs($this->operatorSession(), 'DELETE', self::DOMAINS . "/$id")->status);
        self::assertSame('absent', $this->told());
        self::assertSame('Ticket+7@in.example.com', $this->http('GET', $this->path(), $this->secret)->data()['forward_to']);
        $this->allow('example.com');
        self::assertSame('absent', $this->told(), 'its parent domain does not allow it');
        $this->allow('in.example.com');
        self::assertSame('Ticket+7@in.example.com', $this->told());

        $this->save(null);
        self::assertSame('absent', $this->told());
    }

    public function testASharedMailboxForwardsToo(): void
    {
        $this->allow('in.example.com');
        $base = "/v1/tenants/{$this->tenant->publicId}/shared-mailboxes";
        $created = $this->http('POST', $base, $this->secret, ['address' => 'team@mail.example.com', 'forward_to' => 'team@IN.example.com']);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('shared_mailboxes.create', 201, $created->data());
        self::assertSame('team@in.example.com', $created->data()['forward_to']);
        self::assertSame('team@in.example.com', $this->told('team@mail.example.com'));

        $path = $this->path('shared-mailboxes', (string) $created->data()['id']);
        $refused = $this->patch(['forward_to' => 'team@other.example'], $path);
        self::assertSame([422, '/forward_to', 'domain_not_allowed'], [$refused->status, $refused->data()['errors'][0]['pointer'] ?? null, $refused->data()['errors'][0]['code'] ?? null], $refused->body);
        $changed = $this->patch(['forward_to' => null], $path);
        self::assertSame(200, $changed->status, $changed->body);
        $this->assertMatchesResponseSchema('shared_mailboxes.update', 200, $changed->data());
        self::assertSame('absent', $this->told('team@mail.example.com'));
        self::assertSame([['forward_to' => ['from' => 'team@in.example.com', 'to' => null]]], $this->details('shared_mailbox.updated'));
    }

    public function testAMailboxIsCreatedWithAForward(): void
    {
        $this->allow('in.example.com');
        $base = "/v1/tenants/{$this->tenant->publicId}/mailboxes";
        $input = ['address' => 'two@mail.example.com', 'password' => self::MAILBOX_PASSWORD];
        $refused = $this->http('POST', $base, $this->secret, $input + ['forward_to' => 'a@other.example']);
        self::assertSame([422, 'domain_not_allowed'], [$refused->status, $refused->data()['errors'][0]['code'] ?? null], $refused->body);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mailboxes'));
        $created = $this->http('POST', $base, $this->secret, $input + ['forward_to' => 'a@in.example.com']);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('mailboxes.create', 201, $created->data());
        self::assertSame('a@in.example.com', $this->told('two@mail.example.com'));
        self::assertSame('a@in.example.com', $this->details('mailbox.created')[1]['forward_to'] ?? null);
    }

    public function testWhatIsRefusedOnTheField(): void
    {
        $this->allow('in.example.com');
        $this->allow('mail.example.com');
        foreach ([
            'domain_not_allowed' => ['a@other.example', 'a@example.com', 'a@x.in.example.com'],
            'on_this_server' => ['two@mail.example.com', 'one@MAIL.example.com'],
            'format' => ['', 'in.example.com', '@in.example.com', 'a@', 'a@b@in.example.com', 'a%other.example@in.example.com', 'other.example!a@in.example.com',
                '@relay.example:a@in.example.com', '"a b"@in.example.com', 'a@192.0.2.1', 'a@[192.0.2.1]', 'a@localhost', "a@in.example.com\r\nRCPT TO:<b@example.com>",
                'a@in.example.com, b@in.example.com'],
            'type' => [7, true, ['a@in.example.com']],
            'max_length' => [str_repeat('a', 250) . '@in.example.com'],
        ] as $code => $values) {
            foreach ($values as $value) {
                $r = $this->patch(['forward_to' => $value]);
                self::assertSame([422, '/forward_to', $code], [$r->status, $r->data()['errors'][0]['pointer'] ?? null, $r->data()['errors'][0]['code'] ?? null], var_export($value, true) . ' ' . $r->body);
                $this->assertMatchesResponseSchema('mailboxes.update', 422, $r->data());
            }
        }
        self::assertNull($this->http('GET', $this->path(), $this->secret)->data()['forward_to']);
        self::assertSame([], $this->details('mailbox.updated'));
    }

    /** While its domain is off the list, the saved address stays and no other edit is refused because of it. */
    public function testAnotherEditPassesWhileTheDomainIsOffTheList(): void
    {
        $id = $this->allow('in.example.com');
        $this->save('a@in.example.com');
        $this->services->forwardDomainService()->delete($this->operatorActor(), $id);
        $same = $this->patch(['forward_to' => 'a@in.example.com', 'state' => 'paused']);
        self::assertSame([200, 'paused'], [$same->status, $same->data()['state'] ?? null], $same->body);
        self::assertSame(422, $this->patch(['forward_to' => 'b@in.example.com'])->status, 'a new address there is refused');
        $this->save(null);
        self::assertSame(422, $this->patch(['forward_to' => 'a@in.example.com'])->status, 'once cleared it does not come back');
    }

    public function testTheListOverTheApi(): void
    {
        $operator = $this->operatorSession();
        self::assertSame(['data' => [], 'next_cursor' => null], $this->httpAs($operator, 'GET', self::DOMAINS)->data(), 'empty at first');
        $created = $this->httpAs($operator, 'POST', self::DOMAINS, ['domain' => ' IN.Example.com ']);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('platform_forward_domains.create', 201, $created->data());
        self::assertSame(['in.example.com', 0], [$created->data()['domain'], $created->data()['mailbox_count']]);
        $again = $this->httpAs($operator, 'POST', self::DOMAINS, ['domain' => 'in.example.com']);
        self::assertSame([409, 'exists'], [$again->status, $again->data()['code'] ?? null], $again->body);
        $this->assertMatchesResponseSchema('platform_forward_domains.create', 409, $again->data());
        foreach (['', 'localhost', '192.0.2.1', '*.example.com', 'a@example.com', 'example.com.', 'exa mple.com', 7, null] as $bad) {
            $r = $this->httpAs($operator, 'POST', self::DOMAINS, ['domain' => $bad]);
            self::assertSame([422, '/domain'], [$r->status, $r->data()['errors'][0]['pointer'] ?? null], var_export($bad, true) . ' ' . $r->body);
        }

        // the count: live mailboxes of every tenant, of exactly this domain
        $this->allow('example.com');
        $this->save('a@in.example.com');
        $other = $this->tenant('Other Co');
        $this->services->mailDomainService()->create($this->operatorActor(), $other->publicId, ['domain' => 'other.example.net']);
        $this->services->sharedMailboxService()->create($this->operatorActor(), $other->publicId, ['address' => 'team@other.example.net', 'forward_to' => 'b@in.example.com']);
        $gone = $this->services->sharedMailboxService()->create($this->operatorActor(), $other->publicId, ['address' => 'gone@other.example.net', 'forward_to' => 'c@in.example.com']);
        $this->services->sharedMailboxService()->delete($this->operatorActor(), $other->publicId, $gone->publicId);
        $list = $this->httpAs($operator, 'GET', self::DOMAINS)->data();
        $this->assertMatchesResponseSchema('platform_forward_domains.list', 200, $list);
        self::assertSame(['example.com' => 0, 'in.example.com' => 2], array_column($list['data'], 'mailbox_count', 'domain'));

        $path = self::DOMAINS . '/' . $created->data()['id'];
        self::assertSame(204, $this->httpAs($operator, 'DELETE', $path)->status);
        self::assertSame(404, $this->httpAs($operator, 'DELETE', $path)->status);
        self::assertSame(['example.com'], array_column($this->httpAs($operator, 'GET', self::DOMAINS)->data()['data'], 'domain'));
        self::assertSame([['domain' => 'in.example.com', 'mailboxes' => 0], ['domain' => 'example.com', 'mailboxes' => 0]], $this->details('forward_domain.created'));
        self::assertSame([['domain' => 'in.example.com', 'mailboxes' => 2]], $this->details('forward_domain.deleted'));
    }

    public function testATenantNeitherReadsNorChangesTheList(): void
    {
        $id = $this->allow('in.example.com');
        $owner = $this->signIn($this->member($this->tenant, 'owner', 'owner@example.com'));
        foreach ([['GET', self::DOMAINS, null], ['POST', self::DOMAINS, ['domain' => 'own.example']], ['DELETE', self::DOMAINS . "/$id", null]] as [$method, $path, $body]) {
            foreach ([$this->httpAs($owner, $method, $path, $body), $this->http($method, $path, $this->secret, $body)] as $r) {
                self::assertSame([403, 'operator_required'], [$r->status, $r->data()['code'] ?? null], "$method $path {$r->body}");
                self::assertStringNotContainsString('in.example.com', $r->body);
            }
            self::assertSame(401, $this->http($method, $path, null, $body)->status);
        }
        self::assertSame(['in.example.com'], $this->db->column('SELECT domain FROM mail_forward_domains'));
    }

    public function testEveryChangeIsAuditedAndTellsTheMailServer(): void
    {
        $this->allow('in.example.com');
        $this->db->execute('DELETE FROM mail_changes WHERE id > ?', [0]);
        $steps = [[null, 'a@in.example.com'], ['a@in.example.com', 'b@in.example.com'], ['b@in.example.com', null]];
        foreach ($steps as [, $to]) {
            $this->save($to);
        }
        $this->save(null); // no change: no audit, no feed row
        self::assertSame(array_map(static fn (array $s): array => ['forward_to' => ['from' => $s[0], 'to' => $s[1]]], $steps), $this->details('mailbox.updated'));
        $store = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$this->mailbox]);
        self::assertSame(array_fill(0, 3, ['kind' => 'mailbox.changed', 'mailbox_store_id' => $store]), $this->db->rows('SELECT kind, mailbox_store_id FROM mail_changes ORDER BY id'));
    }

    public function testOverMcp(): void
    {
        $call = function (\Mailkern\Tenancy\Actor $actor, string $name, array $arguments): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $actor);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'] ?? [];
        };
        $operator = $this->operatorActor();
        $key = $this->key($this->tenant, Scope::ALL, 'Tool key')['actor'];
        $added = $call($operator, 'platform_forward_domains_create', ['domain' => 'in.example.com']);
        self::assertSame('in.example.com', $added['structuredContent']['domain'] ?? null, json_encode($added));
        $set = $call($key, 'mailboxes_update', ['tenant' => $this->tenant->publicId, 'mailbox' => $this->mailbox, 'version' => 1, 'forward_to' => 'a@in.example.com']);
        self::assertSame('a@in.example.com', $set['structuredContent']['forward_to'] ?? null, json_encode($set));
        self::assertSame(1, $call($operator, 'platform_forward_domains_list', [])['structuredContent']['data'][0]['mailbox_count'] ?? null);
        $call($key, 'platform_forward_domains_delete', ['forward_domain' => $added['structuredContent']['id']]);
        self::assertSame('a@in.example.com', $this->told(), 'a tenant\'s key removes nothing');
        self::assertFalse($call($operator, 'platform_forward_domains_delete', ['forward_domain' => $added['structuredContent']['id']])['isError'] ?? false);
        self::assertSame('absent', $this->told());
    }

    /** @return list<array<string, mixed>> */
    private function details(string $action): array
    {
        return array_map(static fn (mixed $d): array => json_decode((string) $d, true), $this->db->column('SELECT detail FROM audit_events WHERE action = ? ORDER BY id', [$action]));
    }
}
