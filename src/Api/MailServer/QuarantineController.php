<?php

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\MailServer\MailDirectory;
use Mailkern\MailServer\QuarantineService;

/** quarantine.list, .get, .headers (M6.3), .release and .delete (M1.11 part 3): the tenant's held messages. */
final class QuarantineController
{
    public function __construct(private readonly QuarantineService $quarantine)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'quarantine.list' => $this->list(...),
            'quarantine.get' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->quarantine->get($r->actor, $r->param('tenant'), $r->param('held'))),
            'quarantine.headers' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->quarantine->headers($r->actor, $r->param('tenant'), $r->param('held'))),
            'quarantine.release' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->quarantine->release($r->actor, $r->param('tenant'), $r->param('held'), $r->body)),
            'quarantine.delete' => function (ApiRequest $r): ApiResult {
                $this->quarantine->delete($r->actor, $r->param('tenant'), $r->param('held'));
                return new ApiResult(204, null);
            },
        ];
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
        $state = $q['state'] ?? 'held';
        if (!is_string($state) || !in_array($state, [...QuarantineService::STATES, 'all'], true)) {
            $errors[] = ['pointer' => '/state', 'code' => 'enum', 'message' => 'state is one of: held, released, deleted, expired, evicted, all.'];
        }
        $limitRaw = $q['limit'] ?? 25;
        $limit = is_int($limitRaw) || (is_string($limitRaw) && preg_match('/^\d{1,3}$/', $limitRaw) === 1) ? (int) $limitRaw : 0;
        if ($limit < 1 || $limit > 100) {
            $errors[] = ['pointer' => '/limit', 'code' => 'range', 'message' => 'Limit must be a whole number from 1 to 100.'];
        }
        $cursor = isset($q['cursor']) && $q['cursor'] !== '' ? $q['cursor'] : null;
        if ($cursor !== null && (!is_string($cursor) || !QuarantineService::validCursor($cursor))) {
            $errors[] = ['pointer' => '/cursor', 'code' => 'format', 'message' => 'The cursor is not one this API returned.'];
        }
        $reason = isset($q['reason']) && $q['reason'] !== '' ? $q['reason'] : null;
        if ($reason !== null && (!is_string($reason) || !isset(QuarantineService::REASONS[$reason]))) {
            $errors[] = ['pointer' => '/reason', 'code' => 'enum', 'message' => 'reason is one of: spam, virus.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        /** @var ?string $mailbox */
        /** @var ?string $cursor */
        /** @var ?string $reason */
        $page = $this->quarantine->list($r->actor, $r->param('tenant'), $mailbox, (string) $state, $limit, $cursor, $reason);
        // #1549: what the quarantine holds against the tenant's cap
        return new ApiResult(200, ['data' => $page->items, 'next_cursor' => $page->nextCursor, 'usage' => $this->quarantine->usageFor($r->actor, $r->param('tenant'))]);
    }
}
