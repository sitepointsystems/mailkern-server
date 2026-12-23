<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Usage\UsageRecorder;

/**
 * Usage (slice 10), read-only, through GET /v1/usage: a tenant's *Usage* tab (today against its daily limit,
 * the totals of a range of days and one row per day with every metric) for operators and members whose role
 * includes usage:read; and /usage for operators, every tenant's by day. Nothing here edits anything: the limit
 * is set on the tenant's edit form.
 */
final class UsagePages
{
    /** The most pages of usage one page of the UI reads (a year of six metrics for one tenant is 2196 rows). */
    private const int MAX_CALLS = 3;
    /** The most tenants whose names one page of the platform usage reads; others show their id. */
    private const int NAMES_READ = 200;
    /** The most tenants whose mail storage one page of the platform usage asks the mail server for (#1550). */
    private const int STORAGE_READ = 50;

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', '/usage', 'all'],
            ['GET', '/tenants/{tenant}/usage', 'tenant'],
        ];
    }

    /** @param array<string, string> $params */
    public function tenant(Request $r, array $params, UiContext $ctx): Response
    {
        $range = self::range($r);
        $error = null;
        $first = $ctx->call('usage.list', [], $range + ['tenant' => $params['tenant'], 'limit' => 1000]);
        if ($first->status === 422 && $range !== []) {
            // A range the API refuses: say why, and show the default range.
            $error = FormInput::errors($first)['from'] ?? FormInput::errors($first)['to'] ?? 'Those days cannot be shown.';
            $range = [];
            $first = $ctx->call('usage.list', [], ['tenant' => $params['tenant'], 'limit' => 1000]);
        }
        if (!$first->ok()) {
            return $this->pages->failure($ctx, $first);
        }
        $parent = $this->pages->tenantContext($ctx, $params['tenant'], 'usage');
        if ($parent === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        $report = (array) $first->body;
        $rows = $report['data'];
        $cursor = $report['next_cursor'];
        for ($i = 1; $cursor !== null && $i < self::MAX_CALLS; $i++) {
            $more = $ctx->call('usage.list', [], $range + ['tenant' => $params['tenant'], 'limit' => 1000, 'cursor' => $cursor]);
            if (!$more->ok()) {
                return $this->pages->failure($ctx, $more);
            }
            array_push($rows, ...$more->body['data']);
            $cursor = $more->body['next_cursor'];
        }
        // Every kept day of the range, newest first; days without use read zero. Days before retained_since
        // (#345) are gone, not zero: they get no row.
        $byDay = [];
        foreach ($rows as $row) {
            $byDay[$row['day']][$row['metric']] = (int) $row['count'];
        }
        $days = [];
        $first = max((string) $report['from'], (string) $report['retained_since']);
        for ($day = new \DateTimeImmutable((string) $report['to']); $day->format('Y-m-d') >= $first; $day = $day->modify('-1 day')) {
            $key = $day->format('Y-m-d');
            $days[] = ['day' => $key, 'counts' => $byDay[$key] ?? [], 'used' => isset($byDay[$key])];
        }
        $base = '/tenants/' . rawurlencode($params['tenant']);
        return $this->pages->page($ctx, 'usage/index.twig', [
            'title' => 'Usage of ' . $parent['name'],
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
            'parent' => $parent,
            'report' => $report,
            'days' => $days,
            'labels' => UsageRecorder::LABELS,
            'action' => "$base/usage",
            'held_href' => "$base/messages?message_state=queued",
            'edit_limit_href' => $ctx->user->operator ? '/tenants/' . rawurlencode($params['tenant']) . '/edit' : null,
            'rows' => [],
            'next_href' => null,
            'error' => $error,
        ]);
    }

    /** Every tenant's usage, for operators: one row per day and tenant. @param array<string, string> $params */
    public function all(Request $r, array $params, UiContext $ctx): Response
    {
        if (!$ctx->user->operator) {
            // Members read usage one tenant at a time, on the tenant's Usage tab.
            return $this->pages->failure($ctx, new ApiResult(403, ['detail' => 'Every tenant\'s usage is for platform operators. Your tenants\' usage is on their Usage tab.']));
        }
        $query = self::range($r) + ['limit' => 1000];
        if (isset($r->query['cursor']) && is_string($r->query['cursor']) && $r->query['cursor'] !== '') {
            $query['cursor'] = $r->query['cursor'];
        }
        $error = null;
        $result = $ctx->call('usage.list', [], $query);
        if ($result->status === 422) {
            $error = FormInput::errors($result)['from'] ?? FormInput::errors($result)['to'] ?? FormInput::errors($result)['cursor'] ?? 'Those days cannot be shown.';
            $query = ['limit' => 1000];
            $result = $ctx->call('usage.list', [], $query);
        }
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $rows = [];
        $names = [];
        $storage = [];
        foreach ((array) $result->body['data'] as $row) {
            $key = $row['day'] . ' ' . $row['tenant_id'];
            $id = (string) $row['tenant_id'];
            // Tenants by name, the id as the link's title (QA "looked odd" list); one read per tenant on the page.
            $firstRow = !array_key_exists($id, $names);
            if ($firstRow) {
                $tenant = count($names) < self::NAMES_READ ? $ctx->call('tenants.get', ['tenant' => $id]) : null;
                $names[$id] = $tenant !== null && $tenant->ok() ? (string) $tenant->body['name'] : null;
                // #1550: the tenant's mail storage now, from the mail server, on its first (newest) row on the page
                $storage[$id] = count($storage) < self::STORAGE_READ ? $this->storage($ctx, $id) : null;
            }
            $rows[$key] ??= ['day' => $row['day'], 'tenant_id' => $id, 'tenant_name' => $names[$id], 'href' => '/tenants/' . rawurlencode($id) . '/usage', 'counts' => [],
                'storage' => $firstRow ? $storage[$id] : null, 'storage_row' => $firstRow];
            $rows[$key]['counts'][$row['metric']] = (int) $row['count'];
        }
        $next = $result->body['next_cursor'];
        return $this->pages->page($ctx, 'usage/index.twig', [
            'title' => 'Usage',
            'active_nav' => 'usage',
            'parent' => null,
            'report' => $result->body,
            'days' => [],
            'rows' => array_values($rows),
            'labels' => UsageRecorder::LABELS,
            'action' => '/usage',
            'held_href' => null,
            'edit_limit_href' => null,
            'next_href' => $next === null ? null : '/usage?' . http_build_query(array_intersect_key($query, ['from' => 1, 'to' => 1]) + ['cursor' => $next]),
            'error' => $error,
        ]);
    }

    /**
     * A tenant's mail storage now (#1550), as its usage report has it: null when the mail server gives no figures.
     *
     * @return ?array<string, mixed>
     */
    private function storage(UiContext $ctx, string $tenantId): ?array
    {
        $report = $ctx->call('usage.list', [], ['tenant' => $tenantId, 'limit' => 1]);
        $storage = $report->ok() ? ($report->body['storage'] ?? null) : null;
        return is_array($storage) ? $storage : null;
    }

    /** @return array<string, string> the from and to of the page's query, when given */
    private static function range(Request $r): array
    {
        $range = [];
        foreach (['from', 'to'] as $name) {
            if (isset($r->query[$name]) && is_string($r->query[$name]) && $r->query[$name] !== '') {
                $range[$name] = $r->query[$name];
            }
        }
        return $range;
    }
}
