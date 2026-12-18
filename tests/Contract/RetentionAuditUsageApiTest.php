<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Work item #345 over HTTP and MCP: audit_days and usage_days in every tenant's retention (30 to 3,650, 30 by
 * default); GET /v1/usage reads only the retained window and says where it starts (retained_since, partial),
 * with no error and no made-up rows; and no operation or tool deletes an audit event or a usage count: the
 * retention job is the only deleting path (see Architecture\CodeRulesTest for the code). The clock stands at
 * 2026-12-03 12:00 UTC.
 */
final class RetentionAuditUsageApiTest extends AppTestCase
{
    public function testTheSettingsDefaultTo30DaysAndNeverGoBelow(): void
    {
        $op = $this->operatorSession();
        $plain = $this->httpAs($op, 'POST', '/v1/tenants', ['name' => 'mailkern-plain']);
        self::assertSame(201, $plain->status, $plain->body);
        $this->assertMatchesResponseSchema('tenants.create', 201, $plain->body);
        self::assertSame([30, 30], [$plain->data()['retention_effective']['audit_days'], $plain->data()['retention_effective']['usage_days']], 'the owner\'s 30 days');
        $id = $plain->data()['id'];

        foreach (['audit_days' => 29, 'usage_days' => 3651] as $name => $days) {
            $refused = $this->httpAs($op, 'PATCH', "/v1/tenants/$id", ['retention' => [$name => $days]], ['If-Match' => '"v1"']);
            self::assertSame(422, $refused->status, $name);
            $this->assertMatchesResponseSchema('tenants.update', 422, $refused->data());
            self::assertSame(["/retention/$name", 'range'], [$refused->data()['errors'][0]['pointer'], $refused->data()['errors'][0]['code']]);
        }
        $longer = $this->httpAs($op, 'PATCH', "/v1/tenants/$id", ['retention' => ['audit_days' => 365, 'usage_days' => 90]], ['If-Match' => '"v1"']);
        self::assertSame(200, $longer->status, $longer->body);
        $this->assertMatchesResponseSchema('tenants.update', 200, $longer->body);
        self::assertSame(['message_bodies_days' => 3, 'ledger_days' => 30, 'audit_days' => 365, 'usage_days' => 90, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $longer->data()['retention_effective']);

        // A parent's setting reaches a child without its own, through the children path too.
        $secret = $this->key($this->services->tenantRepository()->find($id) ?? self::fail('no tenant'), Scope::ALL, 'mailkern-parent-key')['secret'];
        $child = $this->http('POST', "/v1/tenants/$id/children", $secret, ['name' => 'mailkern-child', 'retention' => ['usage_days' => 30]]);
        self::assertSame(201, $child->status, $child->body);
        self::assertSame([365, 30], [$child->data()['retention_effective']['audit_days'], $child->data()['retention_effective']['usage_days']]);
    }

    public function testUsageReadsOnlyTheRetainedWindowAndSaysSo(): void
    {
        $tenant = $this->tenant('mailkern-usage');
        $key = $this->key($tenant, [Scope::USAGE_READ], 'mailkern-usage-key');
        // Rows the hourly purge has not reached yet are not shown either: the window is the setting, not luck.
        foreach (['2026-10-20' => 5, '2026-11-02' => 7, '2026-11-03' => 11, '2026-12-01' => 13] as $day => $count) {
            $this->db->insert('usage_daily', ['tenant_id' => $tenant->id, 'day' => $day, 'metric' => 'messages_accepted', 'count' => $count]);
        }

        $wide = $this->http('GET', '/v1/usage', $key['secret'], query: ['from' => '2026-10-01', 'metric' => 'messages_accepted']);
        self::assertSame(200, $wide->status, $wide->body);
        $this->assertMatchesResponseSchema('usage.list', 200, $wide->body);
        self::assertSame(['2026-10-01', '2026-12-03', '2026-11-03', true], [$wide->data()['from'], $wide->data()['to'], $wide->data()['retained_since'], $wide->data()['partial']]);
        self::assertSame(['2026-12-01', '2026-11-03'], array_column($wide->data()['data'], 'day'), 'what exists in the window, and nothing made up');
        self::assertSame(24, $wide->data()['totals']['messages_accepted']);

        $default = $this->http('GET', '/v1/usage', $key['secret']);
        self::assertSame(['2026-11-04', '2026-11-03', false], [$default->data()['from'], $default->data()['retained_since'], $default->data()['partial']]);

        $gone = $this->http('GET', '/v1/usage', $key['secret'], query: ['from' => '2026-10-01', 'to' => '2026-10-31', 'metric' => 'messages_accepted']);
        self::assertSame(200, $gone->status, 'no error for a range that is gone');
        self::assertSame([[], 0, true], [$gone->data()['data'], $gone->data()['totals']['messages_accepted'], $gone->data()['partial']]);

        // A longer setting moves the window back; operators reading every tenant get the window every tenant keeps.
        $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, 1, ['retention' => ['usage_days' => 60]]);
        $longer = $this->http('GET', '/v1/usage', $key['secret'], query: ['from' => '2026-10-01', 'metric' => 'messages_accepted']);
        self::assertSame(['2026-10-04', ['2026-12-01', '2026-11-03', '2026-11-02', '2026-10-20']], [$longer->data()['retained_since'], array_column($longer->data()['data'], 'day')]);
        $all = $this->httpAs($this->operatorSession(), 'GET', '/v1/usage', query: ['from' => '2026-10-01', 'metric' => 'messages_accepted']);
        $this->assertMatchesResponseSchema('usage.list', 200, $all->body);
        self::assertSame(['2026-11-03', true], [$all->data()['retained_since'], $all->data()['partial']]);

        // MCP: the same report.
        $result = json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'usage_list', 'arguments' => ['from' => '2026-10-01']]], $key['actor']), JSON_THROW_ON_ERROR), true)['result'];
        self::assertSame(['2026-10-04', true], [$result['structuredContent']['retained_since'], $result['structuredContent']['partial']]);
    }

    public function testNoOperationOrToolDeletesAnAuditEventOrAUsageCount(): void
    {
        $readers = [];
        foreach ($this->services->openApi()->operations() as $op) {
            if (!preg_match('#^/v1/(audit-events|usage)\b#', $op->path)) {
                continue;
            }
            self::assertSame('GET', $op->method, "$op->id writes to an append-only table");
            $readers[] = $op->id;
        }
        sort($readers);
        self::assertSame(['audit_events.get', 'audit_events.list', 'usage.list'], $readers);
        foreach ($this->services->openApi()->operations() as $op) {
            self::assertDoesNotMatchRegularExpression('/^(audit|usage)/', $op->method === 'GET' ? '' : $op->id, "$op->id");
        }
        $tools = array_column(json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list', 'params' => []], $this->operatorActor()), JSON_THROW_ON_ERROR), true)['result']['tools'], 'name');
        self::assertSame([], array_values(array_filter($tools, static fn (string $t): bool => preg_match('/^(audit|usage)/', $t) === 1 && !preg_match('/_(list|get)$/', $t))));

        // And the API answers a delete with no such route, leaving the event in place.
        $tenant = $this->tenant('mailkern-audit');
        $secret = $this->key($tenant, Scope::ALL, 'mailkern-key')['secret'];
        $event = (string) $this->db->value('SELECT public_id FROM audit_events WHERE tenant_id = ? LIMIT 1', [$tenant->id]);
        $before = (int) $this->db->value('SELECT COUNT(*) FROM audit_events');
        self::assertContains($this->http('DELETE', "/v1/audit-events/$event", $secret)->status, [404, 405]);
        self::assertContains($this->http('DELETE', '/v1/usage', $secret)->status, [404, 405]);
        self::assertGreaterThanOrEqual($before, (int) $this->db->value('SELECT COUNT(*) FROM audit_events'));
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM audit_events WHERE public_id = ?', [$event]));
    }
}
