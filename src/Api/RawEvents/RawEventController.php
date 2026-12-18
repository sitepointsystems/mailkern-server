<?php

declare(strict_types=1);

namespace Mailkern\Api\RawEvents;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Db\ListQuery;
use Mailkern\Feedback\RawEvent;
use Mailkern\Feedback\RawEventRepository;
use Mailkern\Feedback\SnsIngestService;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\SesConnections\SesConnectionRepository;
use Mailkern\Tenants\TenantRepository;

/**
 * Raw provider events (R10), for platform operators only (x-mailkern-access: operator): read, list and
 * replay. Append-only by design (decision 11): there is no operation that edits or deletes one.
 */
final class RawEventController
{
    public function __construct(
        private readonly RawEventRepository $raw,
        private readonly SnsIngestService $ingest,
        private readonly TenantRepository $tenants,
        private readonly SesConnectionRepository $connections,
    ) {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'raw_events.list' => $this->list(...),
            'raw_events.get' => $this->get(...),
            'raw_events.replay' => $this->replay(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        // The list's own state filter takes RawEvent::STATES, not the active/deleted tabs of other lists.
        $query = ListQuery::fromArray(array_diff_key($r->query, ['state' => true]));
        $state = isset($r->query['state']) && $r->query['state'] !== '' ? (string) $r->query['state'] : null;
        if ($state !== null && !in_array($state, RawEvent::STATES, true)) {
            throw Failure::field('/state', 'enum', 'State must be one of: ' . implode(', ', RawEvent::STATES) . '.');
        }
        $tenantId = null;
        if (isset($r->query['tenant']) && $r->query['tenant'] !== '') {
            $tenantId = ($this->tenants->find((string) $r->query['tenant']) ?? throw Failure::notFound('tenant'))->id;
        }
        $connectionId = null;
        if (isset($r->query['ses_connection_id']) && $r->query['ses_connection_id'] !== '') {
            $id = (string) $r->query['ses_connection_id'];
            $connection = Ids::valid($id, SesConnectionRepository::PREFIX) ? $this->connections->find($id) : null;
            $connectionId = $connection?->id ?? throw Failure::notFound('SES connection');
        }
        $page = $this->raw->list($query->limit, $query->cursor, $state, $tenantId, $connectionId, $query->search);
        return new ApiResult(200, ['data' => array_map(static fn (RawEvent $e): array => $e->toApi(), $page->items), 'next_cursor' => $page->nextCursor]);
    }

    private function get(ApiRequest $r): ApiResult
    {
        $event = $this->raw->find($r->param('event'), true) ?? throw Failure::notFound('raw event');
        return new ApiResult(200, $event->toApi());
    }

    private function replay(ApiRequest $r): ApiResult
    {
        $event = $this->ingest->replay($r->actor, $r->param('event'));
        return new ApiResult(200, $event->toApi());
    }
}
