<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Kernel\Failure;
use Mailkern\MailServer\QuarantineService;
use Mailkern\MailServer\SenderRuleService;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeHeldMail;

/**
 * The allow and block lists and the quarantine (M1.11 part 3, work item #529): the rules a sender rule keeps, the
 * lists in the answer mk-mail gets, the quarantine list fed by the trace, release (with allow_sender) and delete
 * through mk-mail's internal API (a fake here; the e2e suite's test 23 runs a real one), who may do what, and MCP.
 */
final class SenderRuleQuarantineApiTest extends AppTestCase
{
    private FakeHeldMail $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeHeldMail();
        $this->services->useHeldMail($this->mail);
    }

    public function testSenderRules(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $secret = $this->key($tenant, [Scope::SPAM_READ, Scope::SPAM_WRITE], 'Lists key')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/sender-rules";

        $tenantRule = $this->http('POST', $path, $secret, ['sender' => ' News@Sender.Example ', 'action' => 'allow']);
        self::assertSame(201, $tenantRule->status, $tenantRule->body);
        $this->assertMatchesResponseSchema('sender_rules.create', 201, $tenantRule->data());
        self::assertSame(['news@sender.example', 'allow', null], [$tenantRule->data()['sender'], $tenantRule->data()['action'], $tenantRule->data()['mailbox_id']]);
        $mailboxRule = $this->http('POST', $path, $secret, ['sender' => 'spam.example', 'action' => 'block', 'mailbox_id' => $mailbox]);
        self::assertSame([201, $mailbox], [$mailboxRule->status, $mailboxRule->data()['mailbox_id'] ?? null], $mailboxRule->body);
        // one rule per sender on a level; the other level may name it too
        self::assertSame([409, 'exists'], [($r = $this->http('POST', $path, $secret, ['sender' => 'news@sender.example', 'action' => 'block']))->status, $r->data()['code'] ?? null]);
        self::assertSame(201, $this->http('POST', $path, $secret, ['sender' => 'news@sender.example', 'action' => 'block', 'mailbox_id' => $mailbox])->status);

        foreach (['', 'example', '@example.com', 'a@b@example.com', 'a b@example.com', 'a/b@example.com', 'a@example..com', '.example.com', str_repeat('a', 250) . '@x.example', 'üser@example.com', '<a@example.com>'] as $bad) {
            $r = $this->http('POST', $path, $secret, ['sender' => $bad, 'action' => 'block']);
            self::assertSame(422, $r->status, "$bad: {$r->body}");
        }
        self::assertSame(422, $this->http('POST', $path, $secret, ['sender' => 'ok.example', 'action' => 'maybe'])->status);
        self::assertSame(422, $this->http('POST', $path, $secret, ['sender' => 'ok.example', 'action' => 'block', 'mailbox_id' => 'mbx_00000000000000000000000000'])->status);

        $list = $this->http('GET', $path, $secret);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('sender_rules.list', 200, $list->data());
        self::assertCount(3, $list->data()['data']);
        self::assertCount(2, $this->http('GET', $path, $secret, query: ['mailbox_id' => $mailbox])->data()['data']);

        // the answer mk-mail gets for the mailbox: its rules and its tenant's
        self::assertSame(
            ['mailbox' => ['allow' => [], 'block' => ['news@sender.example', 'spam.example']], 'tenant' => ['allow' => ['news@sender.example'], 'block' => []]],
            $this->services->mailDirectory()->recipient('inbox@lists.example')?->toInternal()['sender_rules'],
        );

        // delete; audited without the sender
        self::assertSame(204, $this->http('DELETE', "$path/{$mailboxRule->data()['id']}", $secret)->status);
        self::assertSame(404, $this->http('DELETE', "$path/{$mailboxRule->data()['id']}", $secret)->status);
        self::assertSame(['news@sender.example'], $this->services->mailDirectory()->recipient('inbox@lists.example')?->toInternal()['sender_rules']['mailbox']['block']);
        $audit = $this->db->column("SELECT detail FROM audit_events WHERE tenant_id = ? AND action LIKE 'sender_rule.%'", [$tenant->id]);
        self::assertCount(4, $audit);
        self::assertStringNotContainsString('sender.example', implode(' ', array_map('strval', $audit)));

        // the cap
        for ($i = count($this->http('GET', $path, $secret)->data()['data']); $i < SenderRuleService::MAX_PER_TENANT; $i++) {
            $this->db->insert('mail_sender_rules', ['public_id' => 'srl_' . str_pad((string) $i, 26, '0', STR_PAD_LEFT), 'tenant_id' => $tenant->id, 'mailbox_id' => null, 'action' => 'block', 'sender' => "d$i.example", 'created_at' => $this->db->now(), 'created_by_label' => 'Test']);
        }
        self::assertSame([409, 'limit_reached'], [($r = $this->http('POST', $path, $secret, ['sender' => 'one-more.example', 'action' => 'block']))->status, $r->data()['code'] ?? null]);
        self::assertLessThan(64 * 1024, strlen((string) json_encode($this->services->mailDirectory()->recipient('inbox@lists.example')?->toInternal())));
    }

    public function testWhoMayDoWhat(): void
    {
        $tenant = $this->tenant('Acme');
        $other = $this->tenant('Other');
        // #873: members and viewers read the quarantine; releasing and deleting stay the owners'
        foreach ([Scope::QUARANTINE_READ, Scope::QUARANTINE_WRITE, Scope::QUARANTINE_DELETE] as $scope) {
            $read = $scope === Scope::QUARANTINE_READ;
            self::assertSame($read, in_array($scope, Role::scopes(Role::MEMBER), true), $scope);
            self::assertSame($read, in_array($scope, Role::scopes(Role::VIEWER), true), $scope);
            self::assertContains($scope, Role::scopes(Role::OWNER));
        }
        self::assertTrue(Scope::isDelete(Scope::QUARANTINE_DELETE));
        $path = "/v1/tenants/{$tenant->publicId}/quarantine";
        $member = $this->signIn($this->member($tenant, 'member'));
        self::assertSame(200, $this->httpAs($member, 'GET', $path)->status, 'a member reads the quarantine (#873)');
        self::assertSame(403, $this->http('GET', $path, $this->key($tenant, [Scope::SPAM_READ], 'No quarantine')['secret'])->status);
        self::assertSame(200, $this->httpAs($member, 'GET', "/v1/tenants/{$tenant->publicId}/sender-rules")->status);
        self::assertSame(403, $this->httpAs($member, 'POST', "/v1/tenants/{$tenant->publicId}/sender-rules", ['sender' => 'a.example', 'action' => 'block'])->status);
        $theirs = $this->key($other, [Scope::QUARANTINE_READ], 'Theirs')['secret'];
        self::assertSame(404, $this->http('GET', $path, $theirs)->status);
        $owner = $this->signIn($this->member($tenant, 'owner'));
        self::assertSame(200, $this->httpAs($owner, 'GET', $path)->status);
    }

    public function testTheQuarantine(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $trace = $this->held($tenant, $mailbox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1', 'pest@sender.example', str_repeat('cd', 16));
        $this->held($tenant, $mailbox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2', 'other@sender.example', str_repeat('ef', 16));
        $key = $this->key($tenant, [Scope::QUARANTINE_READ, Scope::QUARANTINE_WRITE, Scope::QUARANTINE_DELETE, Scope::SPAM_READ, Scope::SPAM_WRITE], 'Quarantine key');
        $path = "/v1/tenants/{$tenant->publicId}/quarantine";

        $list = $this->http('GET', $path, $key['secret'], query: ['limit' => '1']);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('quarantine.list', 200, $list->data());
        $newest = $list->data()['data'][0];
        self::assertSame(['tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2', 'other@sender.example', '12.5', 'held', 'inbox@lists.example'], [$newest['trace_id'], $newest['sender'], $newest['score'], $newest['state'], $newest['mailbox_address']]);
        $second = $this->http('GET', $path, $key['secret'], query: ['limit' => '1', 'cursor' => (string) $list->data()['next_cursor']]);
        $held = $second->data()['data'][0];
        self::assertSame([$trace, null], [$held['trace_id'], $second->data()['next_cursor']]);
        self::assertSame(422, $this->http('GET', $path, $key['secret'], query: ['state' => 'gone'])->status);
        self::assertSame(422, $this->http('GET', $path, $key['secret'], query: ['cursor' => 'x'])->status);
        // a repeated quarantined event makes no second row
        self::assertSame(2, (int) $this->db->value('SELECT COUNT(*) FROM mail_quarantine'));

        // release, allowing the sender for the mailbox
        $this->mail->answers[] = ['status' => 200, 'body' => ['folder' => 'f-inbox', 'uid' => 7]];
        $released = $this->http('POST', "$path/{$held['id']}/release", $key['secret'], ['allow_sender' => true]);
        self::assertSame(200, $released->status, $released->body);
        $this->assertMatchesResponseSchema('quarantine.release', 200, $released->data());
        self::assertSame('released', $released->data()['held_message']['state']);
        $store = $this->db->row('SELECT t.mail_store_id, m.store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.public_id = ?', [$mailbox]);
        self::assertSame([['release', ['tenant' => $store['mail_store_id'], 'mailbox' => $store['store_id'], 'blob' => str_repeat('cd', 16)]]], $this->mail->calls);
        $event = $this->db->row("SELECT seq, data FROM mail_trace_events WHERE tenant_id = ? AND trace_id = ? AND event = 'released'", [$tenant->id, $trace]);
        self::assertNotNull($event);
        self::assertSame((1 << 21) + 1, (int) $event['seq']);
        self::assertSame(['mailbox' => $mailbox, 'folder' => 'f-inbox', 'uid' => 7, 'via' => 'quarantine.release'], array_diff_key(json_decode((string) $event['data'], true), ['by' => 1]));
        self::assertSame(['pest@sender.example'], $this->services->mailDirectory()->recipient('inbox@lists.example')?->toInternal()['sender_rules']['mailbox']['allow']);
        self::assertNotNull($released->data()['sender_rule_id']);
        // the trace shows it
        $got = $this->services->mailTrace()->get($tenant->id, $trace);
        self::assertContains('released', array_column($got['events'] ?? [], 'event'));

        // not again; nor delete a released one
        self::assertSame([409, 'not_held'], [($r = $this->http('POST', "$path/{$held['id']}/release", $key['secret'], ['allow_sender' => false]))->status, $r->data()['code'] ?? null]);
        self::assertSame([409, 'released'], [($r = $this->http('DELETE', "$path/{$held['id']}", $key['secret']))->status, $r->data()['code'] ?? null]);

        // the other: no room, then gone from the store
        $this->mail->answers[] = ['status' => 409, 'body' => ['error' => 'over_quota']];
        self::assertSame([409, 'over_quota'], [($r = $this->http('POST', "$path/{$newest['id']}/release", $key['secret'], ['allow_sender' => false]))->status, $r->data()['code'] ?? null]);
        self::assertSame('held', $this->db->value('SELECT state FROM mail_quarantine WHERE public_id = ?', [$newest['id']]));
        $this->mail->answers[] = ['status' => 404, 'body' => ['error' => 'not_held']];
        self::assertSame([409, 'gone'], [($r = $this->http('POST', "$path/{$newest['id']}/release", $key['secret'], ['allow_sender' => false]))->status, $r->data()['code'] ?? null]);
        self::assertSame('deleted', $this->db->value('SELECT state FROM mail_quarantine WHERE public_id = ?', [$newest['id']]));
        self::assertSame(204, $this->http('DELETE', "$path/{$newest['id']}", $key['secret'])->status, 'deleting a deleted one is fine');
        self::assertSame(['deleted', 'released'], array_column($this->http('GET', $path, $key['secret'], query: ['state' => 'all'])->data()['data'], 'state'));
    }

    public function testDeleteAndAnUnreachableMailServer(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $this->held($tenant, $mailbox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1', 'pest@sender.example', str_repeat('cd', 16));
        $id = (string) $this->db->value('SELECT public_id FROM mail_quarantine');
        $key = $this->key($tenant, [Scope::QUARANTINE_READ, Scope::QUARANTINE_WRITE, Scope::QUARANTINE_DELETE], 'Quarantine key');
        $path = "/v1/tenants/{$tenant->publicId}/quarantine/$id";

        // allow_sender needs spam:write as well
        self::assertSame([403, 'missing_scope'], [($r = $this->http('POST', "$path/release", $key['secret'], ['allow_sender' => true]))->status, $r->data()['code'] ?? null]);
        $this->mail->fail = true;
        self::assertSame([503, 'mail_server_unavailable'], [($r = $this->http('POST', "$path/release", $key['secret'], ['allow_sender' => false]))->status, $r->data()['code'] ?? null]);
        self::assertSame([503, 'mail_server_unavailable'], [($r = $this->http('DELETE', $path, $key['secret']))->status, $r->data()['code'] ?? null]);
        self::assertSame('held', $this->db->value('SELECT state FROM mail_quarantine'));
        $this->mail->fail = false;
        $this->mail->answers[] = ['status' => 200, 'body' => ['deleted' => true]];
        self::assertSame(204, $this->http('DELETE', $path, $key['secret'])->status);
        self::assertSame('deleted', $this->db->value('SELECT state FROM mail_quarantine'));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'quarantine.deleted'"));
    }

    /**
     * M6.3: what a held message's header says, from mk-mail (a fake here), checked again on the way through; only for
     * a message still held, only with quarantine:read, never another tenant's.
     */
    public function testTheHeaders(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $this->held($tenant, $mailbox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1', 'pest@sender.example', str_repeat('cd', 16));
        $id = (string) $this->db->value('SELECT public_id FROM mail_quarantine');
        $key = $this->key($tenant, [Scope::QUARANTINE_READ], 'Read key');
        $path = "/v1/tenants/{$tenant->publicId}/quarantine/$id/headers";

        $from = array_map(static fn (int $i): array => ['name' => "Name $i", 'email' => "a$i@sender.example"], range(1, 12));
        $this->mail->answers[] = ['status' => 200, 'body' => [
            'subject' => str_repeat('é', 600), 'from' => $from, 'reply_to' => [], 'to' => [['email' => 'inbox@lists.example']], 'cc' => [['name' => '', 'email' => 'x@lists.example'], 'junk'],
            'more_recipients' => 3, 'date' => 'Mon, 7 Dec 2026', 'message_id' => 'held@sender.example', 'cut' => false,
        ]];
        $got = $this->http('GET', $path, $key['secret']);
        self::assertSame(200, $got->status, $got->body);
        $this->assertMatchesResponseSchema('quarantine.headers', 200, $got->data());
        $h = $got->data();
        self::assertSame(['held_message_headers', $id], [$h['object'], $h['id']]);
        self::assertLessThanOrEqual(998, strlen($h['subject']));
        self::assertTrue(mb_check_encoding($h['subject'], 'UTF-8'), 'cut at a character');
        self::assertCount(10, $h['from']);
        self::assertSame([['name' => null, 'email' => 'inbox@lists.example']], $h['to']);
        self::assertSame([['name' => null, 'email' => 'x@lists.example']], $h['cc'], 'an empty name is none, and what is no address is dropped');
        self::assertSame([3, null, 'held@sender.example', false], [$h['more_recipients'], $h['date'], $h['message_id'], $h['cut']], 'a date that is not the form mk-mail sends is dropped');
        $store = $this->db->row('SELECT t.mail_store_id, m.store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.public_id = ?', [$mailbox]);
        self::assertSame([['headers', ['tenant' => $store['mail_store_id'], 'mailbox' => $store['store_id'], 'blob' => str_repeat('cd', 16)]]], $this->mail->calls);
        self::assertSame('held', $this->db->value('SELECT state FROM mail_quarantine'), 'reading changes nothing');

        // who may read it: not a key without quarantine:read (members and viewers hold it since #873)
        $noScope = $this->key($tenant, [Scope::SPAM_READ], 'No quarantine')['secret'];
        self::assertSame(403, $this->http('GET', $path, $noScope)->status);
        $theirs = $this->key($this->tenant('Other'), [Scope::QUARANTINE_READ], 'Theirs')['secret'];
        self::assertSame(404, $this->http('GET', $path, $theirs)->status);
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$tenant->publicId}/quarantine/hld_00000000000000000000000000/headers", $key['secret'])->status);
        self::assertCount(1, $this->mail->calls, 'refused before mk-mail is asked');

        // mk-mail away, then no longer holding it
        $this->mail->fail = true;
        self::assertSame([503, 'mail_server_unavailable'], [($r = $this->http('GET', $path, $key['secret']))->status, $r->data()['code'] ?? null]);
        $this->mail->fail = false;
        $this->mail->answers[] = ['status' => 404, 'body' => ['error' => 'not_held']];
        self::assertSame([409, 'gone'], [($r = $this->http('GET', $path, $key['secret']))->status, $r->data()['code'] ?? null]);
        self::assertSame('deleted', $this->db->value('SELECT state FROM mail_quarantine'));
        self::assertSame([409, 'not_held'], [($r = $this->http('GET', $path, $key['secret']))->status, $r->data()['code'] ?? null]);
    }

    /**
     * M6.3: a message held longer than the tenant's quarantine_days expires in the retention run: mk-mail deletes it
     * and the row says expired, by retention. A longer setting keeps it; mk-mail away keeps it held.
     */
    public function testHeldMessagesExpire(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $this->held($tenant, $mailbox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1', 'pest@sender.example', str_repeat('cd', 16));
        $this->held($tenant, $mailbox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2', 'other@sender.example', str_repeat('ef', 16));
        [$old, $young] = array_map('strval', $this->db->column('SELECT public_id FROM mail_quarantine ORDER BY id'));
        $this->db->execute('UPDATE mail_quarantine SET held_at = ? WHERE public_id = ?', ['2026-12-20 10:00:00.000000', $young]);
        $key = $this->key($tenant, [Scope::QUARANTINE_READ, Scope::QUARANTINE_DELETE], 'Quarantine key');
        $state = fn (string $id): string => (string) $this->db->value('SELECT state FROM mail_quarantine WHERE public_id = ?', [$id]);

        // 30 days and two hours after the first was held: the default 30 days are up for it alone
        $this->clock->set(new \DateTimeImmutable('2027-01-06 12:00:00', new \DateTimeZone('UTC')));
        $this->mail->fail = true;
        self::assertSame(0, $this->services->retentionPurge()->purgeTenant($this->services->tenantRepository()->byId($tenant->id) ?? self::fail('no tenant'))['quarantine_expired']);
        self::assertSame('held', $state($old), 'mk-mail away: it stays held');
        $this->mail->fail = false;

        // a longer setting keeps it
        $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $tenant->version, ['retention' => ['quarantine_days' => 60]]);
        self::assertSame(0, $this->services->retentionPurge()->run()['quarantine_expired'] ?? null);
        self::assertSame([], $this->mail->calls);
        $fresh = $this->services->tenantRepository()->byId($tenant->id) ?? self::fail('no tenant');
        self::assertSame(60, $fresh->effectiveRetention()['quarantine_days']);
        $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $fresh->version, ['retention' => ['quarantine_days' => null]]);

        $this->mail->answers[] = ['status' => 200, 'body' => ['deleted' => true]];
        $counts = $this->services->retentionPurge()->run();
        self::assertSame(1, $counts['quarantine_expired'] ?? null);
        self::assertSame(['expired', 'held'], [$state($old), $state($young)]);
        self::assertSame('delete', $this->mail->calls[0][0] ?? null);
        self::assertSame(QuarantineService::EXPIRED_BY, $this->db->value('SELECT decided_by_label FROM mail_quarantine WHERE public_id = ?', [$old]));
        $record = $this->db->value("SELECT detail FROM audit_events WHERE tenant_id = ? AND action = 'tenant.retention_purged' ORDER BY id DESC LIMIT 1", [$tenant->id]);
        self::assertSame([1, 30], array_values(array_intersect_key(json_decode((string) $record, true), ['quarantine_expired' => 1, 'quarantine_days' => 1])));

        // the list shows it as expired; delete of an expired one is fine and asks mk-mail nothing
        $expired = $this->http('GET', "/v1/tenants/{$tenant->publicId}/quarantine", $key['secret'], query: ['state' => 'expired']);
        $this->assertMatchesResponseSchema('quarantine.list', 200, $expired->data());
        self::assertSame([[$old, 'expired', 'retention', null]], array_map(static fn (array $r): array => [$r['id'], $r['state'], $r['decided_by'], $r['expires_at']], $expired->data()['data']));
        $stillHeld = $this->http('GET', "/v1/tenants/{$tenant->publicId}/quarantine", $key['secret'])->data()['data'];
        self::assertSame([[$young, '2027-01-19T10:00:00.000Z']], array_map(static fn (array $r): array => [$r['id'], $r['expires_at']], $stillHeld), 'held on 20 Dec, kept 30 days');
        self::assertSame(204, $this->http('DELETE', "/v1/tenants/{$tenant->publicId}/quarantine/$old", $key['secret'])->status);
        self::assertCount(1, $this->mail->calls);

        // the setting's range
        foreach ([0, 366, '30'] as $bad) {
            $now = $this->services->tenantRepository()->byId($tenant->id) ?? self::fail('no tenant');
            try {
                $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $now->version, ['retention' => ['quarantine_days' => $bad]]);
                self::fail("quarantine_days $bad was taken");
            } catch (Failure $e) {
                self::assertSame(422, $e->status, (string) $bad);
            }
        }
    }

    public function testOverMcp(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $this->held($tenant, $mailbox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1', 'pest@sender.example', str_repeat('cd', 16));
        $key = $this->key($tenant, [Scope::QUARANTINE_READ, Scope::QUARANTINE_WRITE, Scope::SPAM_READ, Scope::SPAM_WRITE], 'Agent key');
        $call = function (string $name, array $arguments) use ($key): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $key['actor']);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $rule = $call('sender_rules_create', ['tenant' => $tenant->publicId, 'sender' => 'friend.example', 'action' => 'allow']);
        self::assertFalse($rule['isError'] ?? false, json_encode($rule) ?: '');
        self::assertCount(1, $call('sender_rules_list', ['tenant' => $tenant->publicId])['structuredContent']['data']);
        $list = $call('quarantine_list', ['tenant' => $tenant->publicId]);
        $id = $list['structuredContent']['data'][0]['id'] ?? '';
        $this->mail->answers[] = ['status' => 200, 'body' => ['folder' => 'f-inbox', 'uid' => 1]];
        $released = $call('quarantine_release', ['tenant' => $tenant->publicId, 'held' => $id]);
        self::assertFalse($released['isError'] ?? false, json_encode($released) ?: '');
        self::assertSame('released', $released['structuredContent']['held_message']['state']);
        self::assertTrue($call('sender_rules_delete', ['tenant' => $tenant->publicId, 'rule' => $rule['structuredContent']['id']])['isError'] === false);
    }

    /** A live mailbox inbox@lists.example of the tenant; returns its id. */
    private function mailbox(Tenant $tenant): string
    {
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'lists.example', Actor::system());
        $directory->addMailbox($tenant, 'inbox@lists.example', 'mailkern-mailbox-password', Actor::system());
        return (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['inbox@lists.example']);
    }

    /** The trace events mk-mail posts for a message it held for the mailbox (twice, as after an outage); returns the trace id. */
    private function held(Tenant $tenant, string $mailbox, string $trace, string $sender, string $blob): string
    {
        $store = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$mailbox]);
        $events = [
            (object) ['trace_id' => $trace, 'seq' => 1, 'at' => '2026-12-07T10:00:00Z', 'event' => 'mail_from', 'address' => $sender, 'data' => (object) ['code' => 250]],
            (object) ['trace_id' => $trace, 'seq' => 2, 'at' => '2026-12-07T10:00:01Z', 'event' => 'rcpt', 'address' => 'inbox@lists.example', 'data' => (object) ['code' => 250]],
            (object) ['trace_id' => $trace, 'seq' => 3, 'at' => '2026-12-07T10:00:02Z', 'event' => 'spam_verdict', 'data' => (object) ['score' => '12.5', 'outcome' => 'quarantine', 'message_id' => 'held@sender.example']],
            (object) ['trace_id' => $trace, 'seq' => (1 << 20) + 1, 'at' => '2026-12-07T10:00:03Z', 'event' => 'quarantined', 'tenant' => $tenant->publicId,
                'data' => (object) ['mailbox' => $store, 'blob' => $blob, 'blob_size' => 321, 'verdict' => 'quarantine']],
        ];
        $this->services->mailTrace()->ingest($events);
        $this->services->mailTrace()->ingest([$events[3]]);
        return $trace;
    }
}
