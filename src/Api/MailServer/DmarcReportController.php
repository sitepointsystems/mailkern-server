<?php

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\MailServer\DmarcReportService;

/** dmarc_reports.list (M5.6): the DMARC aggregate reports the tenant sent or did not send, newest first. */
final class DmarcReportController
{
    public function __construct(private readonly DmarcReportService $reports)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return ['dmarc_reports.list' => $this->list(...)];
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
        $cursor = isset($q['cursor']) && $q['cursor'] !== '' ? $q['cursor'] : null;
        if ($cursor !== null && (!is_string($cursor) || !Ids::valid($cursor, DmarcReportService::PREFIX))) {
            $errors[] = ['pointer' => '/cursor', 'code' => 'format', 'message' => 'The cursor is not one this API returned.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        /** @var ?string $cursor */
        $page = $this->reports->list($r->actor, $r->param('tenant'), $limit, $cursor);
        return new ApiResult(200, ['data' => $page->items, 'next_cursor' => $page->nextCursor]);
    }
}
