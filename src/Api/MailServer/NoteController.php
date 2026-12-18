<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\NoteService;

/** A mailbox's notes (#741), nested under the mailbox: notes.list and notes.get (notes:read). Read only. */
final class NoteController
{
    public function __construct(private readonly NoteService $notes)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'notes.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->notes->notes($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->query)),
            'notes.get' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->notes->note($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('note'))),
        ];
    }
}
