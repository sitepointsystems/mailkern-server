<?php

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\MailServer\InboundReportService;

/**
 * inbound_reports.list and .get (M6.5): the DMARC aggregate and SMTP TLS reports the tenant's mailboxes received
 * about its own domains, newest first; .get with the summary rows.
 */
final class InboundReportController
{
    public function __construct(private readonly InboundReportService $reports)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'inbound_reports.list' => $this->list(...),
            'inbound_reports.get' => $this->get(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $q = $r->query;
        $errors = [];
        $limitRaw = $q['limit'] ?? 25;
        $limit = is_int($limitRaw) || (is_string($limitRaw) && preg_match('/^\d{1,3}$/', $limitRaw) === 1) ? (int) $limitRaw : 0;
        if ($limit < 1 || $limit > 100) {
            $errors[] = ['pointer' => '/limit', 'code' => 'range', 'message' => 'Limit must be a whole number from 1 to 100.'];
        }
        $kind = isset($q['kind']) && $q['kind'] !== '' ? $q['kind'] : null;
        if ($kind !== null && !in_array($kind, InboundReportService::KINDS, true)) {
            $errors[] = ['pointer' => '/kind', 'code' => 'enum', 'message' => 'kind is dmarc or tlsrpt.'];
        }
        $cursor = isset($q['cursor']) && $q['cursor'] !== '' ? $q['cursor'] : null;
        if ($cursor !== null && (!is_string($cursor) || !Ids::valid($cursor, InboundReportService::PREFIX))) {
            $errors[] = ['pointer' => '/cursor', 'code' => 'format', 'message' => 'The cursor is not one this API returned.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        /** @var ?string $kind */
        /** @var ?string $cursor */
        $page = $this->reports->list($r->actor, $r->param('tenant'), $kind, $limit, $cursor);
        return new ApiResult(200, ['data' => $page->items, 'next_cursor' => $page->nextCursor]);
    }

    private function get(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->reports->get($r->actor, $r->param('tenant'), $r->param('report')));
    }
}
