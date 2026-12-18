<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\TodoService;

/**
 * A mailbox's todos (#1081, docs/TODOS.md), nested under the mailbox: todos.*, todo_tags.list and todo_comments.*
 * (reading with todos:read, every write with todos:write).
 */
final class TodoController
{
    public function __construct(private readonly TodoService $todos)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'todos.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->todos->todos($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->query)),
            'todos.get' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->todos->todo($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('todo'))),
            'todos.create' => fn (ApiRequest $r): ApiResult => new ApiResult(201, $this->todos->create($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->body)),
            'todos.update' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->todos->update($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('todo'), $r->body)),
            'todos.complete' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->todos->complete($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('todo'), $r->body)),
            'todos.reopen' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->todos->reopen($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('todo'))),
            'todos.delete' => function (ApiRequest $r): ApiResult {
                $this->todos->delete($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('todo'), $r->query);
                return new ApiResult(204, null);
            },
            'todo_tags.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->todos->tags($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->query)),
            'todo_comments.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->todos->comments($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->query)),
            'todo_comments.create' => fn (ApiRequest $r): ApiResult => new ApiResult(201, $this->todos->addComment($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->body)),
            'todo_comments.update' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->todos->editComment($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('comment'), $r->body)),
            'todo_comments.delete' => function (ApiRequest $r): ApiResult {
                $this->todos->deleteComment($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('comment'));
                return new ApiResult(204, null);
            },
        ];
    }
}
