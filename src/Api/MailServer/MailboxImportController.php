<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\Import\MailboxImport;
use Mailkern\MailServer\Import\MailboxImportService;

/** The mailbox_imports.* operations (M8.5), nested under their mailbox: owners only (mailbox_imports:read, :write). */
final class MailboxImportController
{
    public function __construct(private readonly MailboxImportService $imports)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'mailbox_imports.list' => $this->list(...),
            'mailbox_imports.create' => function (ApiRequest $r): ApiResult {
                $import = $this->imports->create($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->body)->toApi();
                return new ApiResult(201, $import, ['ETag' => '"v' . $import['version'] . '"']);
            },
            'mailbox_imports.get' => fn (ApiRequest $r): ApiResult => $this->show($this->imports->get($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('import'))),
            'mailbox_imports.pause' => fn (ApiRequest $r): ApiResult => $this->show($this->imports->pause($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('import'))),
            'mailbox_imports.resume' => fn (ApiRequest $r): ApiResult => $this->show($this->imports->resume($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('import'))),
            'mailbox_imports.cancel' => fn (ApiRequest $r): ApiResult => $this->show($this->imports->cancel($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('import'))),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $page = $this->imports->list($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->listQuery());
        return new ApiResult(200, [
            'data' => array_map(static fn (MailboxImport $i): array => $i->toApi(), $page->items),
            'next_cursor' => $page->nextCursor,
        ]);
    }

    private function show(MailboxImport $import): ApiResult
    {
        return ApiResult::resource($import->toApi());
    }
}
