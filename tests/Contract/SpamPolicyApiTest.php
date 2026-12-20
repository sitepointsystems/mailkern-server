<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Kernel\Failure;
use Mailkern\MailServer\SpamPolicy;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The tenant's spam policy (M1.11 part 2, work item #528): the defaults, setting it with its version, the rules a
 * policy must keep, the audit, who may read and set it, MCP, another tenant, and the policy in the answer mk-mail
 * gets for each recipient.
 */
final class SpamPolicyApiTest extends AppTestCase
{
    /** @param array<string, mixed> $body */
    private function put(string $path, string $secret, array $body, ?string $version): \Mailkern\Http\Response
    {
        return $this->http('PATCH', $path, $secret, $body, $version === null ? [] : ['If-Match' => $version]);
    }

    public function testTheDefaultsThenTheTenantsOwn(): void
    {
        $tenant = $this->tenant('Acme');
        $secret = $this->key($tenant, [Scope::SPAM_READ, Scope::SPAM_WRITE], 'Spam key')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/spam-policy";

        $first = $this->http('GET', $path, $secret);
        self::assertSame(200, $first->status, $first->body);
        $this->assertMatchesResponseSchema('spam_policy.get', 200, $first->data());
        self::assertSame(['tag' => 5, 'quarantine' => 10, 'reject' => 15, 'custom' => false, 'version' => 0, 'updated_at' => null], array_intersect_key($first->data(), array_flip(['tag', 'quarantine', 'reject', 'custom', 'version', 'updated_at'])));
        self::assertSame('"v0"', $first->headers['ETag'] ?? null);

        self::assertSame(428, $this->put($path, $secret, ['tag' => 4, 'quarantine' => 8, 'reject' => 20], null)->status);
        self::assertSame(412, $this->put($path, $secret, ['tag' => 4, 'quarantine' => 8, 'reject' => 20], '"v3"')->status);
        $set = $this->put($path, $secret, ['tag' => 4.5, 'quarantine' => null, 'reject' => 20], '"v0"');
        self::assertSame(200, $set->status, $set->body);
        $this->assertMatchesResponseSchema('spam_policy.update', 200, $set->data());
        self::assertSame(['tag' => 4.5, 'quarantine' => null, 'reject' => 20, 'custom' => true, 'version' => 1], array_intersect_key($set->data(), array_flip(['tag', 'quarantine', 'reject', 'custom', 'version'])));
        self::assertSame('"v1"', $set->headers['ETag'] ?? null);
        self::assertStringStartsWith('Spam key', (string) $set->data()['updated_by']);
        $audit = $this->db->row("SELECT * FROM audit_events WHERE action = 'spam_policy.updated' AND tenant_id = ?", [$tenant->id]);
        self::assertNotNull($audit);
        self::assertSame(['before' => ['tag' => 5, 'quarantine' => 10, 'reject' => 15], 'after' => ['tag' => 4.5, 'quarantine' => null, 'reject' => 20]], json_decode((string) $audit['detail'], true));

        // the same again changes nothing; an old version is refused
        $same = $this->put($path, $secret, ['tag' => 4.5, 'quarantine' => null, 'reject' => 20], '"v1"');
        self::assertSame([200, 1], [$same->status, $same->data()['version']]);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'spam_policy.updated'"));
        self::assertSame(412, $this->put($path, $secret, ['tag' => 5, 'quarantine' => 10, 'reject' => 15], '"v0"')->status);
        // every outcome off: GTUBE then reaches nothing but accept, as the tenant chose
        $off = $this->put($path, $secret, ['tag' => null, 'quarantine' => null, 'reject' => null], '"v1"');
        self::assertSame([200, null, null, null, 2], [$off->status, $off->data()['tag'], $off->data()['quarantine'], $off->data()['reject'], $off->data()['version']]);
    }

    public function testWhatAPolicyMustKeep(): void
    {
        $tenant = $this->tenant('Acme');
        $secret = $this->key($tenant, [Scope::SPAM_READ, Scope::SPAM_WRITE], 'Spam key')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/spam-policy";
        $bad = [
            'falling' => [['tag' => 10, 'quarantine' => 5, 'reject' => 15], '/quarantine'],
            'equal' => [['tag' => 5, 'quarantine' => 10, 'reject' => 10], '/reject'],
            'falling over an off one' => [['tag' => 12, 'quarantine' => null, 'reject' => 11], '/reject'],
            'zero' => [['tag' => 0, 'quarantine' => 10, 'reject' => 15], '/tag'],
            'negative' => [['tag' => -1, 'quarantine' => 10, 'reject' => 15], '/tag'],
            'gtube' => [['tag' => 5, 'quarantine' => 10, 'reject' => 1000], '/reject'],
            'two decimals' => [['tag' => 5.25, 'quarantine' => 10, 'reject' => 15], '/tag'],
            'a string' => [['tag' => '5', 'quarantine' => 10, 'reject' => 15], '/tag'],
            'below the current quarantine' => [['reject' => 8], '/reject'],
            'unknown' => [['tag' => 5, 'quarantine' => 10, 'reject' => 15, 'subject' => 'x'], '/subject'],
        ];
        foreach ($bad as $name => [$body, $pointer]) {
            $r = $this->put($path, $secret, $body, '"v0"');
            self::assertSame(422, $r->status, "$name: {$r->body}");
            self::assertContains($pointer, array_column((array) ($r->data()['errors'] ?? []), 'pointer'), $name);
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_spam_policies'));
        self::assertSame(200, $this->put($path, $secret, ['tag' => 0.1, 'quarantine' => 999.8, 'reject' => 999.9], '"v0"')->status, 'the ends of the range');
    }

    /** The virus policy (docs/VIRUS-SCANNING.md section 3): four fields of the same policy, each kept when left out. */
    public function testTheVirusPolicy(): void
    {
        $tenant = $this->tenant('Acme');
        $key = $this->key($tenant, [Scope::SPAM_READ, Scope::SPAM_WRITE], 'Spam key');
        $path = "/v1/tenants/{$tenant->publicId}/spam-policy";
        $virus = static fn (array $data): array => array_intersect_key($data, SpamPolicy::VIRUS);
        self::assertSame(SpamPolicy::VIRUS_DEFAULTS, $virus($this->http('GET', $path, $key['secret'])->data()));

        $set = $this->put($path, $key['secret'], ['virus_action' => 'quarantine', 'virus_unscanned' => 'accept'], '"v0"');
        self::assertSame(200, $set->status, $set->body);
        $this->assertMatchesResponseSchema('spam_policy.update', 200, $set->data());
        $want = ['virus_scan' => 'on', 'virus_action' => 'quarantine', 'virus_unscanned' => 'accept', 'virus_outbound' => 'on'];
        self::assertSame([$want, 5, 1], [$virus($set->data()), $set->data()['tag'], $set->data()['version']]);
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'spam_policy.virus_changed' AND tenant_id = ?", [$tenant->id]), true);
        self::assertSame(['before' => ['virus_action' => 'reject', 'virus_unscanned' => 'defer'], 'after' => ['virus_action' => 'quarantine', 'virus_unscanned' => 'accept']], $detail['virus'] ?? null);

        // the same again changes nothing; a change of the thresholds keeps it
        self::assertSame(1, $this->put($path, $key['secret'], $want, '"v1"')->data()['version']);
        self::assertSame([$want, 2], (static fn (array $d): array => [$virus($d), $d['version']])($this->put($path, $key['secret'], ['tag' => 4], '"v1"')->data()));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'spam_policy.virus_changed'"));
        // a change of both is one change of the policy, with both in its detail
        self::assertSame(200, $this->put($path, $key['secret'], ['tag' => 3, 'virus_scan' => 'off'], '"v2"')->status);
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'spam_policy.updated' ORDER BY id DESC LIMIT 1"), true);
        self::assertSame(['before' => ['virus_scan' => 'on'], 'after' => ['virus_scan' => 'off']], $detail['virus'] ?? null);

        foreach (['virus_scan' => ['yes', true, null, 'ON'], 'virus_action' => ['delete', 'defer', null], 'virus_unscanned' => ['reject', '', ['defer']], 'virus_outbound' => [1, 'auto']] as $field => $bad) {
            foreach ($bad as $value) {
                $r = $this->put($path, $key['secret'], [$field => $value], '"v3"');
                self::assertSame(422, $r->status, "$field: {$r->body}");
                self::assertContains("/$field", array_column((array) ($r->data()['errors'] ?? []), 'pointer'));
            }
        }

        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'spam_policy_update', 'arguments' => ['tenant' => $tenant->publicId, 'version' => 3, 'virus_scan' => 'on', 'virus_outbound' => 'off']]], $key['actor']);
        $result = json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        self::assertFalse($result['isError'] ?? false, json_encode($result) ?: '');
        self::assertSame(['on', 'quarantine', 'accept', 'off'], array_values($virus($result['structuredContent'])));
    }

    /** Security first: SpamPolicy::parse takes anything and either refuses it or gives thresholds mk-mail accepts. */
    public function testFuzzedPoliciesAreRefusedOrValid(): void
    {
        $values = [null, 0, 1, 5, 9.9, 10, 0.1, 0.05, 999.9, 1000, -0.1, 1e20, NAN, INF, '5', true, [], [5], 5.0000001, 7.5, PHP_INT_MAX, PHP_INT_MIN];
        mt_srand(528);
        for ($i = 0; $i < 2000; $i++) {
            $body = [];
            foreach (['tag', 'quarantine', 'reject', 'extra'] as $key) {
                if (mt_rand(0, 9) > ($key === 'extra' ? 7 : 0)) {
                    $body[$key] = $values[mt_rand(0, count($values) - 1)];
                }
            }
            try {
                $t = SpamPolicy::parse($body);
            } catch (Failure $f) {
                self::assertSame(422, $f->status);
                continue;
            }
            $last = 0;
            foreach (['tag', 'quarantine', 'reject'] as $key) {
                self::assertArrayHasKey($key, $t);
                if ($t[$key] === null) {
                    continue;
                }
                self::assertTrue($t[$key] >= SpamPolicy::MIN && $t[$key] <= SpamPolicy::MAX && $t[$key] > $last, json_encode($t) ?: '');
                $last = $t[$key];
            }
        }
        foreach ([null, 'x', 5, [1, 2, 3]] as $notAnObject) {
            try {
                SpamPolicy::parse($notAnObject);
                self::fail('parsed ' . json_encode($notAnObject));
            } catch (Failure $f) {
                self::assertSame(422, $f->status);
            }
        }
    }

    public function testWhoMayReadAndSetItAndAnotherTenant(): void
    {
        $tenant = $this->tenant('Acme');
        $other = $this->tenant('Other');
        $path = "/v1/tenants/{$tenant->publicId}/spam-policy";
        self::assertContains(Scope::SPAM_READ, Role::scopes(Role::MEMBER));
        self::assertContains(Scope::SPAM_READ, Role::scopes(Role::VIEWER));
        self::assertNotContains(Scope::SPAM_WRITE, Role::scopes(Role::MEMBER));
        self::assertContains(Scope::SPAM_WRITE, Role::scopes(Role::OWNER));

        $reader = $this->key($tenant, [Scope::SPAM_READ], 'Reader')['secret'];
        self::assertSame(200, $this->http('GET', $path, $reader)->status);
        self::assertSame(403, $this->put($path, $reader, ['tag' => 4, 'quarantine' => 8, 'reject' => 20], '"v0"')->status);
        $none = $this->key($tenant, [Scope::MAILBOXES_READ], 'Mailboxes only')['secret'];
        self::assertSame(403, $this->http('GET', $path, $none)->status);
        $theirs = $this->key($other, [Scope::SPAM_READ, Scope::SPAM_WRITE], 'Theirs')['secret'];
        self::assertSame(404, $this->http('GET', $path, $theirs)->status);
        self::assertSame(404, $this->put($path, $theirs, ['tag' => 4, 'quarantine' => 8, 'reject' => 20], '"v0"')->status);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_spam_policies'));

        // a member session reads it, and may not set it
        $member = $this->signIn($this->member($tenant, 'member'));
        self::assertSame(200, $this->httpAs($member, 'GET', $path)->status);
        self::assertSame(403, $this->httpAs($member, 'PATCH', $path, ['tag' => 4, 'quarantine' => 8, 'reject' => 20], ['If-Match' => '"v0"'])->status);
    }

    public function testOverMcp(): void
    {
        $tenant = $this->tenant('Acme');
        $key = $this->key($tenant, [Scope::SPAM_READ, Scope::SPAM_WRITE], 'Agent key');
        $call = function (string $name, array $arguments) use ($key): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $key['actor']);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $got = $call('spam_policy_get', ['tenant' => $tenant->publicId]);
        self::assertSame([5, 0], [$got['structuredContent']['tag'] ?? null, $got['structuredContent']['version'] ?? null], json_encode($got) ?: '');
        $set = $call('spam_policy_update', ['tenant' => $tenant->publicId, 'version' => 0, 'tag' => 6, 'quarantine' => 12, 'reject' => null]);
        self::assertFalse($set['isError'] ?? false, json_encode($set) ?: '');
        self::assertSame([6, 12, null, 1], [$set['structuredContent']['tag'], $set['structuredContent']['quarantine'], $set['structuredContent']['reject'], $set['structuredContent']['version']]);
    }

    /** #1555: the subject tag, off by default, set and turned off again, audited, refused when not usable, and in mk-mail's answer. */
    public function testTheSubjectTag(): void
    {
        $tenant = $this->tenant('Acme');
        $key = $this->key($tenant, [Scope::SPAM_READ, Scope::SPAM_WRITE], 'Spam key');
        $path = "/v1/tenants/{$tenant->publicId}/spam-policy";
        self::assertNull($this->http('GET', $path, $key['secret'])->data()['subject_tag']);

        $set = $this->put($path, $key['secret'], ['subject_tag' => '[SPAM]'], '"v0"');
        self::assertSame(200, $set->status, $set->body);
        $this->assertMatchesResponseSchema('spam_policy.update', 200, $set->data());
        self::assertSame(['[SPAM]', 5, 1], [$set->data()['subject_tag'], $set->data()['tag'], $set->data()['version']]);
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'spam_policy.updated' AND tenant_id = ?", [$tenant->id]), true);
        self::assertSame(['before' => null, 'after' => '[SPAM]'], $detail['subject_tag'] ?? null);
        // the same again changes nothing; a threshold change keeps it
        self::assertSame(1, $this->put($path, $key['secret'], ['subject_tag' => '[SPAM]'], '"v1"')->data()['version']);
        self::assertSame(['[SPAM]', 2], (static fn (array $d): array => [$d['subject_tag'], $d['version']])($this->put($path, $key['secret'], ['tag' => 4], '"v1"')->data()));

        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'mail.example.com', Actor::system());
        $directory->addMailbox($tenant, 'one@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        self::assertSame('[SPAM]', $directory->recipient('one@mail.example.com')?->toInternal()['subject_tag']);

        foreach (['', ' [SPAM]', '[SPAM] ', str_repeat('x', 33), "[SP\nAM]", '[SPÄM]', "\t", 5, true, ['[SPAM]']] as $bad) {
            $r = $this->put($path, $key['secret'], ['subject_tag' => $bad], '"v2"');
            self::assertSame(422, $r->status, json_encode($bad) . ": {$r->body}");
            self::assertContains('/subject_tag', array_column((array) ($r->data()['errors'] ?? []), 'pointer'));
        }
        self::assertSame(str_repeat('x', 32), $this->put($path, $key['secret'], ['subject_tag' => str_repeat('x', 32)], '"v2"')->data()['subject_tag']);
        $off = $this->put($path, $key['secret'], ['subject_tag' => null], '"v3"');
        self::assertSame([200, null], [$off->status, $off->data()['subject_tag']]);
        self::assertNull($directory->recipient('one@mail.example.com')?->toInternal()['subject_tag']);
        // a hand-edited value mk-mail could not use goes out as none
        $this->db->execute("UPDATE mail_spam_policies SET subject_tag = ' bad' WHERE tenant_id = ?", [$tenant->id]);
        self::assertNull($directory->recipient('one@mail.example.com')?->toInternal()['subject_tag']);
    }

    public function testTheRecipientAnswerCarriesThePolicy(): void
    {
        $tenant = $this->tenant('Acme');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'mail.example.com', Actor::system());
        $directory->addMailbox($tenant, 'one@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        self::assertSame(['tag' => 50, 'quarantine' => 100, 'reject' => 150], $directory->recipient('one@mail.example.com')?->toInternal()['spam_policy']);
        $this->services->spamPolicyService()->update($this->operatorActor(), $tenant->publicId, 0, ['tag' => 3, 'quarantine' => null, 'reject' => 25.5]);
        self::assertSame(['tag' => 30, 'quarantine' => null, 'reject' => 255], $directory->recipient('one@mail.example.com')?->toInternal()['spam_policy']);
        // an alias answers with its mailbox's tenant's policy
        $this->db->execute('INSERT INTO mail_aliases (tenant_id, mailbox_id, mail_domain_id, address, created_at) SELECT tenant_id, id, mail_domain_id, ?, NOW(3) FROM mailboxes WHERE address = ?', ['hello@mail.example.com', 'one@mail.example.com']);
        self::assertSame(['tag' => 30, 'quarantine' => null, 'reject' => 255], $directory->recipient('hello@mail.example.com')?->toInternal()['spam_policy']);
        // and its virus policy, for received mail and (V4) for sent mail
        $defaults = ['scan' => 'on', 'action' => 'reject', 'unscanned' => 'defer', 'outbound' => 'on'];
        self::assertSame($defaults, $directory->recipient('one@mail.example.com')?->toInternal()['virus_policy']);
        $this->services->spamPolicyService()->update($this->operatorActor(), $tenant->publicId, 1, ['virus_scan' => 'off', 'virus_action' => 'quarantine', 'virus_unscanned' => 'accept', 'virus_outbound' => 'off']);
        foreach (['one@mail.example.com', 'hello@mail.example.com'] as $address) {
            self::assertSame(['scan' => 'off', 'action' => 'quarantine', 'unscanned' => 'accept', 'outbound' => 'off'], $directory->recipient($address)?->toInternal()['virus_policy']);
        }
        // a value the code does not know (a hand-edited row) goes out as the default: mk-mail would refuse the answer
        $this->db->execute("UPDATE mail_spam_policies SET virus_action = 'delete' WHERE tenant_id = ?", [$tenant->id]);
        self::assertSame('reject', $directory->recipient('one@mail.example.com')?->toInternal()['virus_policy']['action']);
        // another tenant keeps the defaults
        $other = $this->tenant('Other');
        $directory->addDomain($other, 'other.example.com', Actor::system());
        $directory->addMailbox($other, 'two@other.example.com', 'mailkern-mailbox-password', Actor::system());
        self::assertSame(['tag' => 50, 'quarantine' => 100, 'reject' => 150], $directory->recipient('two@other.example.com')?->toInternal()['spam_policy']);
        self::assertSame($defaults, $directory->recipient('two@other.example.com')?->toInternal()['virus_policy']);
    }
}
