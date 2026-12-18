<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;

/**
 * DMARC and TLS reports read in (M6.5): what mk-mail posts becomes inbound_reports.list and .get, paged newest first,
 * filtered by kind, with the rows on .get; who may read them, another tenant, MCP, and the prune after 400 days.
 */
final class InboundReportApiTest extends AppTestCase
{
    /** @return array{0: string, 1: string} the tenant's and the mailbox's store ids */
    private function mailbox(Tenant $tenant, string $domain): array
    {
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, $domain, Actor::system());
        $mailbox = $directory->addMailbox($tenant, "dmarc@$domain", 'mailkern-mailbox-password', Actor::system(), 5_000_000, null, ['imap']);
        return [
            (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]),
            (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$mailbox->publicId]),
        ];
    }

    /** @param array{0: string, 1: string} $store */
    private function ingest(array $store, string $kind, string $domain, string $reportId, int $passed = 10, int $failed = 2): void
    {
        $rows = $kind === 'dmarc'
            ? [['count' => $passed, 'source_ip' => '192.0.2.10', 'disposition' => 'none', 'dkim' => 'pass', 'spf' => 'fail', 'header_from' => $domain]]
            : [['count' => $failed, 'result' => 'certificate-expired', 'source_ip' => '203.0.113.9', 'receiving_mx' => "mx.$domain"]];
        $this->tick();
        $answer = $this->services->inboundReportService()->ingest(json_decode(json_encode([
            'tenant' => $store[0], 'mailbox' => $store[1], 'blob' => bin2hex(random_bytes(16)), 'received_at' => '2026-12-08T09:30:00.123Z',
            'report' => ['kind' => $kind, 'org' => 'receiver.example', 'report_id' => $reportId, 'domain' => $domain,
                'begin' => '2026-12-07T00:00:00Z', 'end' => '2026-12-08T00:00:00Z', 'policy' => $kind === 'dmarc' ? 'none' : 'no-policy-found',
                'messages' => $passed + $failed, 'passed' => $passed, 'failed' => $failed, 'records' => 1, 'skipped' => 0, 'rows' => $rows, 'rows_dropped' => 0],
        ], JSON_THROW_ON_ERROR), false, 16, JSON_THROW_ON_ERROR));
        self::assertTrue($answer['kept'], (string) $answer['reason']);
    }

    public function testTheListAndOneReport(): void
    {
        $tenant = $this->tenant('Acme');
        $store = $this->mailbox($tenant, 'acme.example');
        $secret = $this->key($tenant, [Scope::SPAM_READ], 'Reader')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/inbound-reports";
        $empty = $this->http('GET', $path, $secret);
        self::assertSame([200, [], null], [$empty->status, $empty->data()['data'], $empty->data()['next_cursor']]);

        $this->ingest($store, 'dmarc', 'acme.example', 'r1');
        $this->ingest($store, 'tlsrpt', 'acme.example', 't1', 40, 3);
        $this->ingest($store, 'dmarc', 'news.acme.example', 'r2', 5, 0);
        $page = $this->http('GET', $path, $secret, query: ['limit' => '2']);
        self::assertSame(200, $page->status, $page->body);
        $this->assertMatchesResponseSchema('inbound_reports.list', 200, $page->data());
        self::assertSame([['news.acme.example', 'dmarc'], ['acme.example', 'tlsrpt']], array_map(static fn (array $r): array => [$r['policy_domain'], $r['kind']], $page->data()['data']));
        self::assertArrayNotHasKey('rows', $page->data()['data'][0], 'the list has no rows');
        $next = $this->http('GET', $path, $secret, query: ['limit' => '2', 'cursor' => (string) $page->data()['next_cursor']]);
        self::assertSame([['r1'], null], [array_column($next->data()['data'], 'report_id'), $next->data()['next_cursor']]);
        $tls = $this->http('GET', $path, $secret, query: ['kind' => 'tlsrpt']);
        self::assertSame(['t1'], array_column($tls->data()['data'], 'report_id'));
        self::assertSame(422, $this->http('GET', $path, $secret, query: ['kind' => 'arf'])->status);
        self::assertSame(422, $this->http('GET', $path, $secret, query: ['cursor' => 'dmr_nope'])->status);

        $id = (string) $tls->data()['data'][0]['id'];
        $one = $this->http('GET', "$path/$id", $secret);
        self::assertSame(200, $one->status, $one->body);
        $this->assertMatchesResponseSchema('inbound_reports.get', 200, $one->data());
        self::assertSame(['tlsrpt', 43, 40, 3, 'dmarc@acme.example'], [$one->data()['kind'], $one->data()['messages'], $one->data()['passed'], $one->data()['failed'], $one->data()['mailbox_address']]);
        self::assertSame([['count' => 3, 'result' => 'certificate-expired', 'source_ip' => '203.0.113.9', 'receiving_mx' => 'mx.acme.example']], $one->data()['rows']);
        self::assertSame(404, $this->http('GET', "$path/irp_01KC0Q3W5Z9N7RB4XAV2D6HJTM", $secret)->status);
        self::assertSame(404, $this->http('GET', "$path/nope", $secret)->status);
    }

    public function testWhoMayReadThemAndAnotherTenant(): void
    {
        $tenant = $this->tenant('Acme');
        $other = $this->tenant('Other');
        $this->ingest($this->mailbox($tenant, 'acme.example'), 'dmarc', 'acme.example', 'r1');
        $path = "/v1/tenants/{$tenant->publicId}/inbound-reports";
        $id = (string) $this->db->value('SELECT public_id FROM mail_inbound_reports');
        $none = $this->key($tenant, [Scope::MAILBOXES_READ], 'Mailboxes only')['secret'];
        self::assertSame(403, $this->http('GET', $path, $none)->status);
        self::assertSame(403, $this->http('GET', "$path/$id", $none)->status);
        $theirs = $this->key($other, [Scope::SPAM_READ], 'Theirs')['secret'];
        self::assertSame(404, $this->http('GET', $path, $theirs)->status);
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$other->publicId}/inbound-reports/$id", $theirs)->status);
        self::assertSame([], $this->http('GET', "/v1/tenants/{$other->publicId}/inbound-reports", $theirs)->data()['data']);
        // the other tenant's mailbox gets a report about our domain: not kept for them
        $otherStore = $this->mailbox($other, 'other.example');
        $answer = $this->services->inboundReportService()->ingest(json_decode(json_encode([
            'tenant' => $otherStore[0], 'mailbox' => $otherStore[1], 'blob' => 'b', 'received_at' => '2026-12-08T09:30:00Z',
            'report' => ['kind' => 'dmarc', 'org' => 'receiver.example', 'report_id' => 'x', 'domain' => 'acme.example', 'begin' => '2026-12-07T00:00:00Z',
                'end' => '2026-12-08T00:00:00Z', 'policy' => 'none', 'messages' => 0, 'passed' => 0, 'failed' => 0, 'records' => 0, 'skipped' => 0, 'rows' => [], 'rows_dropped' => 0],
        ], JSON_THROW_ON_ERROR), false, 16, JSON_THROW_ON_ERROR));
        self::assertSame(['kept' => false, 'reason' => 'not_own_domain'], $answer);
        // a member session reads them
        $member = $this->signIn($this->member($tenant, 'member'));
        self::assertSame(200, $this->httpAs($member, 'GET', "$path/$id")->status);
    }

    public function testOverMcp(): void
    {
        $tenant = $this->tenant('Acme');
        $this->ingest($this->mailbox($tenant, 'acme.example'), 'dmarc', 'acme.example', 'r1');
        $key = $this->key($tenant, [Scope::SPAM_READ], 'Agent key');
        $call = function (string $name, array $arguments) use ($key): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $key['actor']);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $list = $call('inbound_reports_list', ['tenant' => $tenant->publicId]);
        self::assertFalse($list['isError'] ?? false, json_encode($list) ?: '');
        self::assertSame(['acme.example'], array_column($list['structuredContent']['data'], 'policy_domain'));
        $one = $call('inbound_reports_get', ['tenant' => $tenant->publicId, 'report' => $list['structuredContent']['data'][0]['id']]);
        self::assertFalse($one['isError'] ?? false, json_encode($one) ?: '');
        self::assertSame(10, $one['structuredContent']['rows'][0]['count']);
    }

    public function testTheirDomainsAreTheSameNameOrOneUnderTheOther(): void
    {
        $tenant = $this->tenant('Acme');
        $store = $this->mailbox($tenant, 'mail.acme.example');
        $this->ingest($store, 'dmarc', 'acme.example', 'parent');
        $this->ingest($store, 'dmarc', 'mail.acme.example', 'same');
        $this->ingest($store, 'dmarc', 'eu.mail.acme.example', 'child');
        self::assertSame(3, (int) $this->db->value('SELECT COUNT(*) FROM mail_inbound_reports WHERE tenant_id = ?', [$tenant->id]));
        // a deleted mailbox's reports go when the mailbox row does; the prune removes them after 400 days
        $task = new \Mailkern\Jobs\Tasks\InboundReportPruneTask($this->services->inboundReportService());
        self::assertSame('mail_inbound_reports.prune', $task->name());
        self::assertSame('removed 0', $task->run($this->clock->now()));
        self::assertSame('removed 3', $task->run($this->clock->now()->modify('+401 days')));
    }
}
