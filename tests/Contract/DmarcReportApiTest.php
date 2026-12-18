<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Kernel\Ids;
use Mailkern\MailServer\DmarcReportService;
use Mailkern\MailServer\SpamPolicyService;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * DMARC aggregate reports out (M5.6): the switch in the spam policy (off by default, audited on its own), the list of
 * reports with its paging, who may read and set them, MCP, and another tenant.
 */
final class DmarcReportApiTest extends AppTestCase
{
    use SendingFixtures;

    private function report(Tenant $tenant, string $domain, string $state = 'sent'): string
    {
        $this->tick();
        $id = Ids::make(DmarcReportService::PREFIX, $this->clock->now());
        $this->db->execute(
            'INSERT INTO mail_dmarc_reports (public_id, tenant_id, policy_domain, day, report_id, messages, records, recipients, state, note, submission_id, created_at)'
            . " VALUES (?, ?, ?, '2026-12-02', ?, 4, 2, 1, ?, 'Sent to 1 address from dmarc-reports@news.example.', NULL, ?)",
            [$id, $tenant->id, $domain, 'mk20261202.' . $domain, $state, $this->db->format($this->clock->now())],
        );
        return $id;
    }

    public function testTheSwitchIsOffUntilTurnedOn(): void
    {
        $tenant = $this->tenant('Acme');
        $secret = $this->key($tenant, [Scope::SPAM_READ, Scope::SPAM_WRITE], 'Spam key')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/spam-policy";
        self::assertFalse($this->http('GET', $path, $secret)->data()['dmarc_reports']);

        // Without a verified sending domain no report could go out, so the switch stays off and says why (#709).
        $refused = $this->http('PATCH', $path, $secret, ['dmarc_reports' => true], ['If-Match' => '"v0"']);
        self::assertSame(409, $refused->status, $refused->body);
        $this->assertMatchesResponseSchema('spam_policy.update', 409, $refused->data());
        self::assertSame(['sending_not_set_up', SpamPolicyService::NO_SENDING], [$refused->data()['code'], $refused->data()['detail']]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id]));

        $this->readyToSend($tenant);
        $on =$this->http('PATCH', $path, $secret, ['dmarc_reports' => true], ['If-Match' => '"v0"']);
        self::assertSame(200, $on->status, $on->body);
        $this->assertMatchesResponseSchema('spam_policy.update', 200, $on->data());
        self::assertSame([true, 5, 10, 15, 1], [$on->data()['dmarc_reports'], $on->data()['tag'], $on->data()['quarantine'], $on->data()['reject'], $on->data()['version']], 'the thresholds keep the defaults');
        self::assertSame(1, (int) $this->db->value('SELECT dmarc_reports FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id]));
        $audit = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'spam_policy.dmarc_reports_on'"), true);
        self::assertSame(['before' => false, 'after' => true], $audit['dmarc_reports']);

        // thresholds alone keep the switch; the same again changes nothing
        $tag = $this->http('PATCH', $path, $secret, ['tag' => 4], ['If-Match' => '"v1"']);
        self::assertSame([true, 4, 2], [$tag->data()['dmarc_reports'], $tag->data()['tag'], $tag->data()['version']]);
        self::assertSame(2, $this->http('PATCH', $path, $secret, ['dmarc_reports' => true], ['If-Match' => '"v2"'])->data()['version']);
        self::assertSame(422, $this->http('PATCH', $path, $secret, ['dmarc_reports' => 'yes'], ['If-Match' => '"v2"'])->status);
        $off = $this->http('PATCH', $path, $secret, ['dmarc_reports' => false], ['If-Match' => '"v2"']);
        self::assertSame([false, 3], [$off->data()['dmarc_reports'], $off->data()['version']]);
        // the mail server's answer has no use for it: it stays the thresholds only
        self::assertSame(['tag' => 40, 'quarantine' => 100, 'reject' => 150], $this->services->spamPolicyService()->forTenant($tenant->id)->toInternal());
    }

    public function testTheListPagesNewestFirst(): void
    {
        $tenant = $this->tenant('Acme');
        $secret = $this->key($tenant, [Scope::SPAM_READ], 'Reader')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/dmarc-reports";
        $empty = $this->http('GET', $path, $secret);
        self::assertSame([200, [], null], [$empty->status, $empty->data()['data'], $empty->data()['next_cursor']]);

        $first = $this->report($tenant, 'one.example');
        $this->report($tenant, 'two.example', 'skipped');
        $third = $this->report($tenant, 'three.example');
        $page = $this->http('GET', $path, $secret, query: ['limit' => '2']);
        self::assertSame(200, $page->status, $page->body);
        $this->assertMatchesResponseSchema('dmarc_reports.list', 200, $page->data());
        self::assertSame(['three.example', 'two.example'], array_column($page->data()['data'], 'policy_domain'));
        self::assertSame($third, $page->data()['data'][0]['id']);
        self::assertSame(['dmarc_report', $tenant->publicId, '2026-12-02', 4, 'sent'], [$page->data()['data'][0]['object'], $page->data()['data'][0]['tenant_id'], $page->data()['data'][0]['day'], $page->data()['data'][0]['messages'], $page->data()['data'][0]['state']]);
        $next = $this->http('GET', $path, $secret, query: ['limit' => '2', 'cursor' => (string) $page->data()['next_cursor']]);
        self::assertSame([[$first], null], [array_column($next->data()['data'], 'id'), $next->data()['next_cursor']]);

        self::assertSame(422, $this->http('GET', $path, $secret, query: ['limit' => '0'])->status);
        self::assertSame(422, $this->http('GET', $path, $secret, query: ['cursor' => 'hld_nope'])->status);
    }

    public function testWhoMayReadAndSetThemAndAnotherTenant(): void
    {
        $tenant = $this->tenant('Acme');
        $other = $this->tenant('Other');
        $this->report($tenant, 'one.example');
        $path = "/v1/tenants/{$tenant->publicId}/dmarc-reports";
        $none = $this->key($tenant, [Scope::MAILBOXES_READ], 'Mailboxes only')['secret'];
        self::assertSame(403, $this->http('GET', $path, $none)->status);
        $reader = $this->key($tenant, [Scope::SPAM_READ], 'Reader')['secret'];
        self::assertSame(403, $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/spam-policy", $reader, ['dmarc_reports' => true], ['If-Match' => '"v0"'])->status);
        $theirs = $this->key($other, [Scope::SPAM_READ, Scope::SPAM_WRITE], 'Theirs')['secret'];
        self::assertSame(404, $this->http('GET', $path, $theirs)->status);
        self::assertSame([], $this->http('GET', "/v1/tenants/{$other->publicId}/dmarc-reports", $theirs)->data()['data'], 'their own list holds none of ours');
        // a member session reads the list
        $member = $this->signIn($this->member($tenant, 'member'));
        self::assertSame(200, $this->httpAs($member, 'GET', $path)->status);
    }

    public function testOverMcp(): void
    {
        $tenant = $this->tenant('Acme');
        $this->report($tenant, 'one.example');
        $key = $this->key($tenant, [Scope::SPAM_READ, Scope::SPAM_WRITE], 'Agent key');
        $call = function (string $name, array $arguments) use ($key): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $key['actor']);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $this->readyToSend($tenant);
        $list = $call('dmarc_reports_list', ['tenant' => $tenant->publicId]);
        self::assertFalse($list['isError'] ?? false, json_encode($list) ?: '');
        self::assertSame(['one.example'], array_column($list['structuredContent']['data'], 'policy_domain'));
        $set = $call('spam_policy_update', ['tenant' => $tenant->publicId, 'version' => 0, 'dmarc_reports' => true]);
        self::assertFalse($set['isError'] ?? false, json_encode($set) ?: '');
        self::assertTrue($set['structuredContent']['dmarc_reports']);
    }
}
