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
 * The catch-all of a mail domain (work item #1704, slice S2 of the plan #1695): set, changed and removed over the API and
 * MCP, and what the mail server is told about an address then, each answer checked against its contract.
 */
final class MailDomainCatchAllTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string MAILBOX_PASSWORD = 'mailkern-mailbox-password';

    private Tenant $tenant;
    private string $secret;
    /** The domain with the catch-all, post.example.com. */
    private string $post;
    /** inbox@example.com, in another mail domain of the tenant. */
    private string $inbox;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $this->tenant = $this->tenant('Catch Co');
        $this->secret = $this->key($this->tenant, Scope::ALL, 'Mail key')['secret'];
        $domains = $this->services->mailDomainService();
        $domains->create($this->operatorActor(), $this->tenant->publicId, ['domain' => 'example.com']);
        $this->post = $domains->create($this->operatorActor(), $this->tenant->publicId, ['domain' => 'post.example.com'])->publicId;
        $this->inbox = $this->mailbox('inbox@example.com');
    }

    /** @param list<string> $aliases */
    private function mailbox(string $address, array $aliases = []): string
    {
        return $this->services->mailboxService()->create($this->operatorActor(), $this->tenant->publicId, ['address' => $address, 'password' => self::MAILBOX_PASSWORD, 'aliases' => $aliases])->publicId;
    }

    private function path(): string
    {
        return "/v1/tenants/{$this->tenant->publicId}/mail-domains/{$this->post}";
    }

    /** Set (or with null remove) the catch-all of post.example.com at its current version. */
    private function set(?string $mailbox): void
    {
        $version = (int) $this->db->value('SELECT version FROM mail_domains WHERE public_id = ?', [$this->post]);
        $r = $this->http('PATCH', $this->path(), $this->secret, ['catch_all_mailbox_id' => $mailbox], ['If-Match' => "\"v$version\""]);
        self::assertSame(200, $r->status, $r->body);
        $this->assertMatchesResponseSchema('mail_domains.update', 200, $r->data());
        self::assertSame($mailbox, $r->data()['catch_all']['mailbox_id'] ?? null);
    }

    /** @return array{int, string, ?string, ?string} status, address or problem code, mailbox_address, via */
    private function recipient(string $address): array
    {
        $r = $this->services->httpKernel()->handle(new Request('GET', '/internal/v1/recipients/' . rawurlencode($address), 'int-' . bin2hex(random_bytes(4)),
            ['authorization' => 'Bearer ' . self::TOKEN], [], '', [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
        $op = (new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml'))->operation('internalRecipient');
        self::assertSame([], (new SchemaValidator())->errors(json_decode($r->body, false, 512, JSON_THROW_ON_ERROR), $op->responses[(string) $r->status] ?? []), $r->body);
        $data = $r->data();
        return [$r->status, (string) ($data['address'] ?? $data['code']), $data['mailbox_address'] ?? null, $data['via'] ?? null];
    }

    private const array UNKNOWN = [404, 'unknown_recipient', null, null];

    public function testAnUnknownAddressGoesToTheCatchAllOfItsOwnDomainOnly(): void
    {
        self::assertSame(self::UNKNOWN, $this->recipient('abc123@post.example.com'), 'no catch-all: refused as before');
        $this->set($this->inbox);
        self::assertSame([200, 'abc123@post.example.com', 'inbox@example.com', 'catch_all'], $this->recipient('ABC123@post.example.com'));
        self::assertSame([200, 'postmaster@post.example.com', 'inbox@example.com', 'catch_all'], $this->recipient('postmaster@post.example.com'));
        self::assertSame(self::UNKNOWN, $this->recipient('abc123@example.com'), 'the tenant\'s other domain has none');

        // a live mailbox or alias wins
        $this->mailbox('one@post.example.com', ['hello@post.example.com']);
        self::assertSame([200, 'one@post.example.com', 'one@post.example.com', 'mailbox'], $this->recipient('one@post.example.com'));
        self::assertSame([200, 'hello@post.example.com', 'one@post.example.com', 'alias'], $this->recipient('hello@post.example.com'));

        // a caught address is never a login name
        $this->assertRefused(fn () => $this->services->mailDirectory()->authenticate('abc123@post.example.com', self::MAILBOX_PASSWORD, 'imap'), 401, 'unauthenticated');

        // inbound off: the domain takes nothing, the catch-all neither
        $this->db->execute('UPDATE mail_domains SET inbound_enabled = 0 WHERE public_id = ?', [$this->post]);
        self::assertSame([404, 'not_local', null, null], $this->recipient('abc123@post.example.com'));
        self::assertNull($this->services->mailDirectory()->recipient('abc123@post.example.com'));
        $this->db->execute('UPDATE mail_domains SET inbound_enabled = 1 WHERE public_id = ?', [$this->post]);

        $this->set(null);
        self::assertSame(self::UNKNOWN, $this->recipient('abc123@post.example.com'));
    }

    /** D-3: a deleted mailbox's address and its aliases stay refused until it is erased; then the catch-all takes them. */
    public function testADeletedMailboxesAddressesAreNotCaughtUntilItIsErased(): void
    {
        $this->set($this->inbox);
        $gone = $this->mailbox('gone@post.example.com', ['former@post.example.com']);
        $mailboxes = "/v1/tenants/{$this->tenant->publicId}/mailboxes";
        self::assertSame(200, $this->http('DELETE', "$mailboxes/$gone", $this->secret)->status);
        self::assertSame(self::UNKNOWN, $this->recipient('gone@post.example.com'));
        self::assertSame(self::UNKNOWN, $this->recipient('former@post.example.com'));

        $this->erase("$mailboxes/$gone");
        self::assertSame([200, 'gone@post.example.com', 'inbox@example.com', 'catch_all'], $this->recipient('gone@post.example.com'));
        self::assertSame([200, 'former@post.example.com', 'inbox@example.com', 'catch_all'], $this->recipient('former@post.example.com'));
    }

    /** @return list<array<string, mixed>> what the preview said would be deleted */
    private function erase(string $path): array
    {
        $preview = $this->http('POST', "$path/permanent-delete/preview", $this->secret);
        self::assertSame(200, $preview->status, $preview->body);
        $erased = $this->http('DELETE', "$path/permanent", $this->secret, null, ['Mailkern-Confirm' => (string) $preview->data()['confirm_token']]);
        self::assertSame(204, $erased->status, $erased->body);
        return $preview->data()['will_delete'];
    }

    public function testTheCatchAllMailboxPausedDeletedRestoredAndErased(): void
    {
        $caught = [200, 'abc123@post.example.com', 'inbox@example.com', 'catch_all'];
        $this->set($this->inbox);
        $this->db->execute("UPDATE mailboxes SET state = 'paused' WHERE public_id = ?", [$this->inbox]);
        self::assertSame($caught, $this->recipient('abc123@post.example.com'), 'a paused mailbox still receives');

        $path = "/v1/tenants/{$this->tenant->publicId}/mailboxes/{$this->inbox}";
        self::assertSame(200, $this->http('DELETE', $path, $this->secret)->status);
        self::assertSame(self::UNKNOWN, $this->recipient('abc123@post.example.com'));
        self::assertSame(['mailbox_id' => $this->inbox, 'address' => 'inbox@example.com'], $this->http('GET', $this->path(), $this->secret)->data()['catch_all'], 'still named: restoring brings it back');
        self::assertSame(200, $this->http('POST', "$path/restore", $this->secret)->status);
        self::assertSame($caught, $this->recipient('abc123@post.example.com'));

        self::assertSame(200, $this->http('DELETE', $path, $this->secret)->status);
        $entries = array_values(array_filter($this->erase($path), static fn (array $e): bool => $e['type'] === 'catch_all'));
        self::assertSame([['type' => 'catch_all', 'count' => 1, 'description' => 'This mailbox is the catch-all of post.example.com; mail to unknown addresses there is refused from then on']], $entries);
        self::assertNull($this->http('GET', $this->path(), $this->secret)->data()['catch_all'], 'erased, the catch-all is off');
        self::assertSame(self::UNKNOWN, $this->recipient('abc123@post.example.com'));
    }

    public function testASharedMailboxCanBeTheCatchAllAndItsErasureSaysSo(): void
    {
        $shared = $this->services->sharedMailboxService()->create($this->operatorActor(), $this->tenant->publicId, ['address' => 'team@example.com']);
        $this->set($shared->publicId);
        self::assertSame([200, 'abc123@post.example.com', 'team@example.com', 'catch_all'], $this->recipient('abc123@post.example.com'));
        $path = "/v1/tenants/{$this->tenant->publicId}/shared-mailboxes/{$shared->publicId}";
        self::assertSame(200, $this->http('DELETE', $path, $this->secret)->status);
        self::assertContains('catch_all', array_column($this->erase($path), 'type'));
    }

    public function testWhatIsRefused(): void
    {
        $deleted = $this->mailbox('old@example.com');
        $this->services->mailboxService()->delete($this->operatorActor(), $this->tenant->publicId, $deleted);
        foreach (['not-an-id', 'inbox@example.com', '', 7, true, 'mbx_' . str_repeat('0', 26), $deleted] as $bad) {
            $r = $this->http('PATCH', $this->path(), $this->secret, ['catch_all_mailbox_id' => $bad], ['If-Match' => '"v1"']);
            self::assertSame([422, '/catch_all_mailbox_id'], [$r->status, $r->data()['errors'][0]['pointer'] ?? null], var_export($bad, true) . ' ' . $r->body);
            $this->assertMatchesResponseSchema('mail_domains.update', 422, $r->data());
        }
        $stale = $this->http('PATCH', $this->path(), $this->secret, ['catch_all_mailbox_id' => $this->inbox], ['If-Match' => '"v9"']);
        self::assertSame(412, $stale->status, $stale->body);
        $reader = $this->key($this->tenant, [Scope::MAIL_DOMAINS_READ], 'Reader')['secret'];
        self::assertSame(403, $this->http('PATCH', $this->path(), $reader, ['catch_all_mailbox_id' => $this->inbox], ['If-Match' => '"v1"'])->status);
        self::assertNull($this->http('GET', $this->path(), $reader)->data()['catch_all']);
        self::assertSame(1, (int) $this->db->value('SELECT version FROM mail_domains WHERE public_id = ?', [$this->post]));

        // a mailbox in a deleted mail domain receives nothing, so it is no catch-all
        $this->db->execute("UPDATE mail_domains SET deleted_at = NOW(3) WHERE domain = 'example.com'");
        self::assertSame(422, $this->http('PATCH', $this->path(), $this->secret, ['catch_all_mailbox_id' => $this->inbox], ['If-Match' => '"v1"'])->status);
    }

    public function testADomainIsCreatedWithACatchAll(): void
    {
        $created = $this->http('POST', "/v1/tenants/{$this->tenant->publicId}/mail-domains", $this->secret, ['domain' => 'new.example.com', 'catch_all_mailbox_id' => $this->inbox]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('mail_domains.create', 201, $created->data());
        self::assertSame(['mailbox_id' => $this->inbox, 'address' => 'inbox@example.com'], $created->data()['catch_all']);
        self::assertSame('catch_all', $this->recipient('any@new.example.com')[3]);
    }

    public function testSettingAndRemovingIsAuditedAndTellsTheMailServer(): void
    {
        $second = $this->mailbox('second@example.com');
        $this->db->execute('DELETE FROM mail_changes WHERE id > ?', [0]);
        $steps = [[null, $this->inbox], [$this->inbox, $second], [$second, null]];
        foreach ($steps as $i => [, $to]) {
            $this->set($to);
            self::assertSame($i + 2, (int) $this->db->value('SELECT version FROM mail_domains WHERE public_id = ?', [$this->post]));
        }
        $this->set(null); // no change: no version, no audit, no feed row
        $details = array_map(static fn (mixed $d): array => json_decode((string) $d, true), $this->db->column("SELECT detail FROM audit_events WHERE action = 'mail_domain.updated' ORDER BY id"));
        self::assertSame(array_map(static fn (array $s): array => ['catch_all' => ['from' => $s[0], 'to' => $s[1]]], $steps), $details);
        self::assertSame(array_fill(0, 3, ['kind' => 'domain.changed', 'domain' => 'post.example.com']), $this->db->rows('SELECT kind, domain FROM mail_changes ORDER BY id'));
    }

    /** The foreign key and the cascades meet in a ring: a domain whose catch-all is its own mailbox, and a whole tenant. */
    public function testADomainAndATenantWithACatchAllCanBeErased(): void
    {
        $own = $this->mailbox('own@post.example.com');
        $this->set($own);
        $this->services->mailboxService()->delete($this->operatorActor(), $this->tenant->publicId, $own);
        self::assertSame(200, $this->http('DELETE', $this->path(), $this->secret)->status);
        $this->erase($this->path());
        self::assertNull($this->db->value('SELECT id FROM mailboxes WHERE public_id = ?', [$own]));

        $this->services->mailDomainService()->create($this->operatorActor(), $this->tenant->publicId, ['domain' => 'last.example.com', 'catch_all_mailbox_id' => $this->inbox]);
        $this->db->execute('DELETE FROM tenants WHERE id = ?', [$this->tenant->id]);
        self::assertSame([0, 0], [(int) $this->db->value('SELECT COUNT(*) FROM mail_domains'), (int) $this->db->value('SELECT COUNT(*) FROM mailboxes')]);
    }

    public function testOverMcp(): void
    {
        $actor = $this->key($this->tenant, Scope::ALL, 'Tool key')['actor'];
        $call = function (string $name, array $arguments) use ($actor): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => ['tenant' => $this->tenant->publicId, 'mail_domain' => $this->post] + $arguments]], $actor);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $set = $call('mail_domains_update', ['version' => 1, 'catch_all_mailbox_id' => $this->inbox]);
        self::assertFalse($set['isError'] ?? false, json_encode($set));
        $expected = ['mailbox_id' => $this->inbox, 'address' => 'inbox@example.com'];
        self::assertSame($expected, $set['structuredContent']['catch_all']);
        self::assertSame($expected, $call('mail_domains_get', [])['structuredContent']['catch_all']);
        self::assertNull($call('mail_domains_update', ['version' => 2, 'catch_all_mailbox_id' => null])['structuredContent']['catch_all']);
    }
}
