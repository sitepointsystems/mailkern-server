<?php

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Kernel\Failure;
use Mailkern\MailServer\MailTrace;
use Mailkern\MailServer\MailTraceStatusService;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\TenantRepository;

/**
 * The mail trace, read-only (M1.13; docs/MAILSERVER.md, section 3): mail_traces.search and mail_traces.get, nested
 * under their tenant, with mail_traces:read; and the platform's own trace (#1551), platform_mail_traces.search and
 * platform_mail_traces.get, for operators only. Nothing here or anywhere else edits or deletes a trace event.
 */
final class MailTraceController
{
    public function __construct(private readonly MailTrace $trace, private readonly TenantRepository $tenants, private readonly MailTraceStatusService $status)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'mail_traces.search' => $this->search(...),
            'mail_traces.get' => $this->get(...),
            // #1551: the platform's own trace (mail_connection_events), operators only (x-mailkern-access: operator)
            'platform_mail_traces.search' => $this->platformSearch(...),
            'platform_mail_traces.get' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->trace->platformGet($r->param('trace')) ?? throw Failure::notFound('mail trace')),
            // #2358: whether the traces come in on time, operators only
            'platform_mail_trace_status.get' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->status->get($r->actor)),
        ];
    }

    private function platformSearch(ApiRequest $r): ApiResult
    {
        $q = $r->query;
        $errors = [];
        $filters = [];
        $address = $q['address'] ?? null;
        if ($address !== null && $address !== '') {
            if (!is_string($address) || strlen($address) > 254 || preg_match('/^[\x21-\x7e]+@[\x21-\x7e]+$/', $address) !== 1) {
                $errors[] = ['pointer' => '/address', 'code' => 'format', 'message' => 'address is an e-mail address, at most 254 characters.'];
            } else {
                $filters['address'] = $address;
            }
        }
        foreach (['since', 'until'] as $key) {
            $v = $q[$key] ?? null;
            if ($v === null || $v === '') {
                continue;
            }
            $t = is_string($v) ? MailTrace::time($v) : null;
            $t === null
                ? $errors[] = ['pointer' => "/$key", 'code' => 'format', 'message' => "$key is a date and time like 2026-12-06T12:00:00Z."]
                : $filters[$key] = $t;
        }
        $limitRaw = $q['limit'] ?? 25;
        $limit = is_int($limitRaw) || (is_string($limitRaw) && preg_match('/^\d{1,3}$/', $limitRaw) === 1) ? (int) $limitRaw : 0;
        if ($limit < 1 || $limit > 100) {
            $errors[] = ['pointer' => '/limit', 'code' => 'range', 'message' => 'Limit must be a whole number from 1 to 100.'];
        }
        $cursor = isset($q['cursor']) && $q['cursor'] !== '' ? $q['cursor'] : null;
        if ($cursor !== null && (!is_string($cursor) || !MailTrace::validPlatformCursor($cursor))) {
            $errors[] = ['pointer' => '/cursor', 'code' => 'format', 'message' => 'The cursor is not one this API returned.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        $page = $this->trace->platformSearch($filters, $limit, $cursor === null ? null : (string) $cursor);
        return new ApiResult(200, ['data' => $page->items, 'next_cursor' => $page->nextCursor]);
    }

    private function search(ApiRequest $r): ApiResult
    {
        $tenantId = $this->tenant($r);
        $q = $r->query;
        $errors = [];
        $text = static function (string $key, int $max) use ($q, &$errors): ?string {
            $v = $q[$key] ?? null;
            if ($v === null || $v === '') {
                return null;
            }
            if (!is_string($v) || strlen($v) > $max || preg_match('/^[\x21-\x7e]+$/', $v) !== 1) {
                $errors[] = ['pointer' => "/$key", 'code' => 'format', 'message' => "$key is printable text without spaces, at most $max characters."];
                return null;
            }
            return $v;
        };
        $filters = [
            'recipient' => $text('recipient', 254),
            'sender' => $text('sender', 254),
            'message_id' => $text('message_id', 255),
            'outcome' => $text('outcome', 16),
        ];
        foreach (['recipient', 'sender'] as $key) {
            if ($filters[$key] !== null && !str_contains($filters[$key], '@')) {
                $errors[] = ['pointer' => "/$key", 'code' => 'format', 'message' => "$key is an e-mail address."];
            }
        }
        if ($filters['outcome'] !== null && !in_array($filters['outcome'], MailTrace::OUTCOMES, true)) {
            $errors[] = ['pointer' => '/outcome', 'code' => 'enum', 'message' => 'outcome is one of: ' . implode(', ', MailTrace::OUTCOMES) . '.'];
        }
        foreach (['since', 'until'] as $key) {
            $v = $q[$key] ?? null;
            if ($v === null || $v === '') {
                continue;
            }
            $t = is_string($v) ? MailTrace::time($v) : null;
            $t === null
                ? $errors[] = ['pointer' => "/$key", 'code' => 'format', 'message' => "$key is a date and time like 2026-12-06T12:00:00Z."]
                : $filters[$key] = $t;
        }
        $limitRaw = $q['limit'] ?? 25;
        $limit = is_int($limitRaw) || (is_string($limitRaw) && preg_match('/^\d{1,3}$/', $limitRaw) === 1) ? (int) $limitRaw : 0;
        if ($limit < 1 || $limit > 100) {
            $errors[] = ['pointer' => '/limit', 'code' => 'range', 'message' => 'Limit must be a whole number from 1 to 100.'];
        }
        $cursor = isset($q['cursor']) && $q['cursor'] !== '' ? $q['cursor'] : null;
        if ($cursor !== null && (!is_string($cursor) || !MailTrace::validCursor($cursor))) {
            $errors[] = ['pointer' => '/cursor', 'code' => 'format', 'message' => 'The cursor is not one this API returned.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        $page = $this->trace->search($tenantId, $filters, $limit, $cursor === null ? null : (string) $cursor);
        return new ApiResult(200, ['data' => $page->items, 'next_cursor' => $page->nextCursor]);
    }

    private function get(ApiRequest $r): ApiResult
    {
        $trace = $this->trace->get($this->tenant($r), $r->param('trace')) ?? throw Failure::notFound('mail trace');
        return new ApiResult(200, $trace);
    }

    /** The tenant in the path, which the actor reaches with mail_traces:read. */
    private function tenant(ApiRequest $r): int
    {
        $tenant = $this->tenants->find($r->param('tenant')) ?? throw Failure::notFound('tenant');
        Access::requireTenant($r->actor, $tenant->id, 'tenant');
        Access::requireScope($r->actor, Scope::MAIL_TRACES_READ, $tenant->id);
        return $tenant->id;
    }
}
