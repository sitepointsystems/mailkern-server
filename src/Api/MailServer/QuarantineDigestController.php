<?php

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\MailServer\MailDirectory;
use Mailkern\MailServer\QuarantineDigestService;

/** quarantine_digests.list (M6.4): the digests the tenant's mailboxes got, or were not given, newest first. */
final class QuarantineDigestController
{
    public function __construct(private readonly QuarantineDigestService $digests)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return ['quarantine_digests.list' => $this->list(...)];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $q = $r->query;
        $errors = [];
        $mailbox = $q['mailbox_id'] ?? null;
        if ($mailbox === '') {
            $mailbox = null;
        }
        if ($mailbox !== null && (!is_string($mailbox) || !Ids::valid($mailbox, MailDirectory::MAILBOX_PREFIX))) {
            $errors[] = ['pointer' => '/mailbox_id', 'code' => 'format', 'message' => 'mailbox_id is a mailbox id (mbx_…).'];
        }
        $limitRaw = $q['limit'] ?? 25;
        $limit = is_int($limitRaw) || (is_string($limitRaw) && preg_match('/^\d{1,3}$/', $limitRaw) === 1) ? (int) $limitRaw : 0;
        if ($limit < 1 || $limit > 100) {
            $errors[] = ['pointer' => '/limit', 'code' => 'range', 'message' => 'Limit must be a whole number from 1 to 100.'];
        }
        $cursor = isset($q['cursor']) && $q['cursor'] !== '' ? $q['cursor'] : null;
        if ($cursor !== null && (!is_string($cursor) || !QuarantineDigestService::validCursor($cursor))) {
            $errors[] = ['pointer' => '/cursor', 'code' => 'format', 'message' => 'The cursor is not one this API returned.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        /** @var ?string $mailbox */
        /** @var ?string $cursor */
        $page = $this->digests->list($r->actor, $r->param('tenant'), $mailbox, $limit, $cursor);
        return new ApiResult(200, ['data' => $page->items, 'next_cursor' => $page->nextCursor]);
    }
}
