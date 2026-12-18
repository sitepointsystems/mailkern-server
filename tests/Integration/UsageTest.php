<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Usage\UsageRecorder;

/**
 * Usage (docs/PLAN.md slice 10): the counters of usage_daily against the ledger of slices 7 and 8. Every
 * metric, on the right UTC day, each message once however often its job runs or its feedback arrives.
 */
final class UsageTest extends AppTestCase
{
    use SendingFixtures;
    use FeedbackFixtures;

    private Tenant $tenant;
    private Actor $owner;
    /** @var array{connection: string, connection_id: int, domain: string, domain_id: int, from: string} */
    private array $setup;

    protected function setUp(): void
    {
        parent::setUp();
        $this->tenant = $this->tenant();
        $this->owner = $this->actorFor($this->member($this->tenant, 'owner', 'owner@example.com'));
        $this->setup = $this->readyToSend($this->tenant);
        $this->useFakeSns();
    }

    /**
     * What the ledger says, per day and metric: accepted from messages.accepted_at; delivered, hard-bounced and
     * complained from delivery_events, each message once, on the day of its first such event.
     *
     * @return array<string, array<string, int>> day => metric => count
     */
    private function ledger(): array
    {
        $ledger = [];
        foreach ($this->db->rows('SELECT DATE(accepted_at) AS day, COUNT(*) AS n FROM messages WHERE tenant_id = ? AND accepted_at IS NOT NULL GROUP BY DATE(accepted_at)', [$this->tenant->id]) as $row) {
            $ledger[(string) $row['day']][UsageRecorder::ACCEPTED] = (int) $row['n'];
        }
        foreach (UsageRecorder::FROM_FEEDBACK as $type => $metric) {
            $rows = $this->db->rows(
                'SELECT DATE(e.occurred_at) AS day, COUNT(*) AS n FROM delivery_events e WHERE e.id IN (SELECT MIN(f.id) FROM delivery_events f WHERE f.tenant_id = ? AND f.type = ? GROUP BY f.message_id) GROUP BY DATE(e.occurred_at)',
                [$this->tenant->id, $type],
            );
            foreach ($rows as $row) {
                $ledger[(string) $row['day']][$metric] = (int) $row['n'];
            }
        }
        return $ledger;
    }

    /** @return array<string, array<string, int>> day => metric => count, as usage_daily holds it */
    private function counters(): array
    {
        $counters = [];
        foreach ($this->db->rows('SELECT day, metric, count FROM usage_daily WHERE tenant_id = ?', [$this->tenant->id]) as $row) {
            $counters[substr((string) $row['day'], 0, 10)][(string) $row['metric']] = (int) $row['count'];
        }
        return $counters;
    }

    /** @param array<string, array<string, int>> $counts @return array<string, array<string, int>> */
    private static function sorted(array $counts): array
    {
        ksort($counts);
        return array_map(static function (array $metrics): array {
            ksort($metrics);
            return $metrics;
        }, $counts);
    }

    public function testCountsMatchTheLedgerForEveryMetric(): void
    {
        $connection = $this->setup['connection_id'];
        $key = $this->key($this->tenant);
        $apiRequests = ['2026-12-03' => 0, '2026-12-04' => 0];

        // 2026-12-03: four messages accepted.
        $delivered = $this->sendOne($this->owner, $this->tenant, 'one@example.org');
        $bounced = $this->sendOne($this->owner, $this->tenant, 'gone@example.org');
        $soft = $this->sendOne($this->owner, $this->tenant, 'full@example.org');
        $complained = $this->sendOne($this->owner, $this->tenant, 'angry@example.org');

        // The job of an accepted message runs again (a redelivered job): skipped, not counted again.
        self::assertSame('skipped', $this->services->dispatcher()->dispatch($this->messageId($delivered['id']), 'mailkern-test-worker')['outcome']);
        // SES's own Send event for it: the message was counted as accepted already.
        $this->feedback($connection, FakeSns::sesEvent('Send', $delivered['ses_id'], $delivered['id'], 'one@example.org'));

        // Feedback, with duplicates: SNS again, and SES publishing the same event twice.
        $delivery = $this->sns->notification($this->topicOf($connection), FakeSns::sesEvent('Delivery', $delivered['ses_id'], $delivered['id'], 'one@example.org'));
        $this->services->snsIngestService()->handle($this->tokenOf($connection), FakeSns::body($delivery));
        $this->services->snsIngestService()->handle($this->tokenOf($connection), FakeSns::body($delivery));
        $this->feedback($connection, FakeSns::sesEvent('Delivery', $delivered['ses_id'], $delivered['id'], 'one@example.org'));
        $this->feedback($connection, FakeSns::sesEvent('Bounce', $bounced['ses_id'], $bounced['id'], 'gone@example.org'));
        $this->feedback($connection, FakeSns::sesEvent('Bounce', $bounced['ses_id'], $bounced['id'], 'gone@example.org', ['bounce' => ['feedbackId' => 'mailkern-test-bounce-again']]));
        $this->feedback($connection, FakeSns::softBounce($soft['ses_id'], $soft['id'], 'full@example.org'));
        $this->feedback($connection, FakeSns::sesEvent('Delivery', $complained['ses_id'], $complained['id'], 'angry@example.org'));
        $this->feedback($connection, FakeSns::sesEvent('Complaint', $complained['ses_id'], $complained['id'], 'angry@example.org'));
        $this->feedback($connection, FakeSns::sesEvent('Complaint', $complained['ses_id'], $complained['id'], 'angry@example.org', ['complaint' => ['feedbackId' => 'mailkern-test-complaint-again']]));

        // API requests with the key, over HTTP and MCP, answered or refused; the UI's session calls are not counted.
        $requests = fn (): int => $this->services->usageRecorder()->count($this->tenant->id, UsageRecorder::API_REQUESTS, '2026-12-03');
        self::assertSame(200, $this->http('GET', '/v1/me', $key['secret'])->status);
        self::assertSame(1, $requests(), 'an answered HTTP request');
        self::assertSame(404, $this->http('GET', '/v1/tenants/' . $this->tenant->publicId . '/messages/msg_01M8XWD5G0CKY98FJ243S5H2R9', $key['secret'])->status);
        self::assertSame(2, $requests(), 'a refused HTTP request');
        $mcp = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'me_get', 'arguments' => []]], $key['actor']);
        self::assertFalse($mcp['result']['isError'] ?? true, json_encode($mcp));
        self::assertSame(3, $requests(), 'an MCP tool call');
        self::assertSame(200, $this->http('GET', '/v1/usage', $key['secret'])->status);
        self::assertSame(4, $requests(), 'reading usage is a request too');
        $apiRequests['2026-12-03'] += 4;
        self::assertSame(401, $this->http('GET', '/v1/me', 'mk_live_not-a-key')->status, 'no key, no tenant: nothing to count');
        $session = $this->signIn($this->plainUser('viewer@example.com'));
        $this->services->membershipService()->create($this->operatorActor(), $this->tenant->publicId, ['email' => 'viewer@example.com', 'role' => 'viewer']);
        self::assertSame(200, $this->httpAs($session, 'GET', '/v1/me')->status);

        // 2026-12-04, just after midnight UTC: the soft-bounced message arrives after all; one more message.
        $this->clock->set(new \DateTimeImmutable('2026-12-04 00:05:00', new \DateTimeZone('UTC')));
        $this->feedback($connection, FakeSns::sesEvent('Delivery', $soft['ses_id'], $soft['id'], 'full@example.org', ['delivery' => ['timestamp' => '2026-12-04T00:04:00.000Z']]));
        $later = $this->sendOne($this->owner, $this->tenant, 'later@example.org');
        $this->feedback($connection, FakeSns::sesEvent('Delivery', $later['ses_id'], $later['id'], 'later@example.org', ['delivery' => ['timestamp' => '2026-12-04T00:05:30.000Z']]));
        self::assertSame(200, $this->http('GET', '/v1/me', $key['secret'])->status);
        $apiRequests['2026-12-04'] += 1;

        // Every metric matches the ledger, day by day.
        $ledger = $this->ledger();
        foreach ($apiRequests as $day => $n) {
            $ledger[$day][UsageRecorder::API_REQUESTS] = $n;
        }
        $counters = self::sorted($this->counters());
        self::assertSame(self::sorted($ledger), $counters);

        // And the numbers are what happened: nothing counted twice, nothing missing.
        self::assertSame([
            '2026-12-03' => [UsageRecorder::API_REQUESTS => 4, UsageRecorder::ACCEPTED => 4, UsageRecorder::BOUNCED => 1, UsageRecorder::COMPLAINED => 1, UsageRecorder::DELIVERED => 2],
            '2026-12-04' => [UsageRecorder::API_REQUESTS => 1, UsageRecorder::ACCEPTED => 1, UsageRecorder::DELIVERED => 2],
        ], $counters);

        // The report reads the same counters; SMTP messages exist as a metric and read zero.
        $report = $this->call($this->operatorActor(), 'usage.list', [], ['tenant' => $this->tenant->publicId, 'from' => '2026-12-03', 'to' => '2026-12-04']);
        self::assertSame(200, $report->status);
        $this->assertMatchesResponseSchema('usage.list', 200, $report->body);
        self::assertSame([
            UsageRecorder::ACCEPTED => 5, UsageRecorder::DELIVERED => 4, UsageRecorder::BOUNCED => 1,
            UsageRecorder::COMPLAINED => 1, UsageRecorder::API_REQUESTS => 5, UsageRecorder::SMTP_MESSAGES => 0,
            UsageRecorder::VIRUS_SCANNED => 0, UsageRecorder::VIRUS_INFECTED => 0, UsageRecorder::VIRUS_UNSCANNED => 0,
        ], $report->body['totals']);
        self::assertSame(UsageRecorder::METRICS, $report->body['metrics']);
        self::assertSame(
            ['2026-12-04', '2026-12-04', '2026-12-04', '2026-12-03', '2026-12-03', '2026-12-03', '2026-12-03', '2026-12-03'],
            array_column($report->body['data'], 'day'),
            'newest day first',
        );
        self::assertSame([UsageRecorder::ACCEPTED, UsageRecorder::DELIVERED, UsageRecorder::API_REQUESTS], array_slice(array_column($report->body['data'], 'metric'), 0, 3), 'in the metrics\' order within a day');
    }

    public function testTheReportPagesAndFiltersByMetricAndRange(): void
    {
        $other = $this->tenant('Other');
        $recorder = $this->services->usageRecorder();
        $this->clock->set(new \DateTimeImmutable('2026-12-01 09:00:00', new \DateTimeZone('UTC')));
        $recorder->increment($this->tenant->id, UsageRecorder::API_REQUESTS, 3);
        $recorder->increment($other->id, UsageRecorder::API_REQUESTS, 7);
        $this->clock->set(new \DateTimeImmutable('2026-12-03 09:00:00', new \DateTimeZone('UTC')));
        $recorder->increment($this->tenant->id, UsageRecorder::API_REQUESTS, 2);
        $recorder->increment($this->tenant->id, UsageRecorder::ACCEPTED, 4);
        $recorder->increment($other->id, UsageRecorder::ACCEPTED, 1);

        $operator = $this->operatorActor();
        // Every tenant, paged two rows at a time, without gaps or repeats.
        $seen = [];
        $cursor = null;
        do {
            $page = $this->call($operator, 'usage.list', [], array_filter(['limit' => '2', 'cursor' => $cursor]));
            self::assertSame(200, $page->status);
            self::assertNull($page->body['tenant_id']);
            self::assertNull($page->body['today'], 'today belongs to one tenant\'s report');
            foreach ($page->body['data'] as $row) {
                $seen[] = $row['day'] . ' ' . $row['tenant_id'] . ' ' . $row['metric'] . ' ' . $row['count'];
            }
            $cursor = $page->body['next_cursor'];
        } while ($cursor !== null);
        self::assertCount(5, $seen);
        self::assertSame($seen, array_values(array_unique($seen)));
        self::assertSame(['accepted' => 5, 'api' => 12], [
            'accepted' => $this->call($operator, 'usage.list')->body['totals'][UsageRecorder::ACCEPTED],
            'api' => $this->call($operator, 'usage.list')->body['totals'][UsageRecorder::API_REQUESTS],
        ]);

        // One metric, one range.
        $filtered = $this->call($operator, 'usage.list', [], ['tenant' => $this->tenant->publicId, 'metric' => UsageRecorder::API_REQUESTS, 'from' => '2026-12-02', 'to' => '2026-12-03']);
        self::assertSame([UsageRecorder::API_REQUESTS => 2], $filtered->body['totals']);
        self::assertSame([['tenant_id' => $this->tenant->publicId, 'day' => '2026-12-03', 'metric' => UsageRecorder::API_REQUESTS, 'count' => 2]], $filtered->body['data']);

        // The default range is the last 30 days, ending today.
        $default = $this->call($operator, 'usage.list', [], ['tenant' => $this->tenant->publicId]);
        self::assertSame(['2026-11-04', '2026-12-03'], [$default->body['from'], $default->body['to']]);
    }

    public function testBadQueriesAreRefusedWithTheField(): void
    {
        $operator = $this->operatorActor();
        foreach ([
            [['from' => '2026-12-31', 'to' => '2026-12-01'], '/from', 'range'],
            [['from' => '2025-01-01', 'to' => '2026-12-01'], '/from', 'range'],
            [['from' => '2026-02-30'], '/from', 'format'],
            [['to' => 'yesterday'], '/to', 'format'],
            [['metric' => 'opens'], '/metric', 'enum'],
            [['limit' => '0'], '/limit', 'range'],
            [['limit' => '1001'], '/limit', 'range'],
            [['cursor' => 'bm9wZQ'], '/cursor', 'format'],
        ] as [$query, $field, $code]) {
            $result = $this->call($operator, 'usage.list', [], $query);
            self::assertSame(422, $result->status, json_encode($query));
            self::assertSame([$field, $code], [$result->body['errors'][0]['pointer'], $result->body['errors'][0]['code']], json_encode($query));
            $this->assertMatchesResponseSchema('usage.list', 422, $result->body);
        }
        self::assertSame(404, $this->call($operator, 'usage.list', [], ['tenant' => 'tnt_01M8XWD5G0CKY98FJ243S5H2R9'])->status);
    }
}
