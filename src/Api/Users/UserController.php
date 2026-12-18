<?php

declare(strict_types=1);

namespace Mailkern\Api\Users;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Auth\ViewAs;
use Mailkern\Users\Session;
use Mailkern\Users\User;
use Mailkern\Users\UserService;

/** The users.* operations, including an operator's view of a user's sessions. */
final class UserController
{
    public function __construct(private readonly UserService $users, private readonly ViewAs $viewAs)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'users.list' => $this->list(...),
            'users.create' => $this->create(...),
            'users.get' => $this->get(...),
            'users.update' => $this->update(...),
            'users.delete' => $this->delete(...),
            'users.restore' => $this->restore(...),
            'users.permanent_delete_preview' => $this->preview(...),
            'users.delete_permanently' => $this->deletePermanently(...),
            'users.sessions.list' => $this->sessions(...),
            'users.sessions.revoke' => $this->revokeSession(...),
            'users.initial_password' => $this->initialPassword(...),
            'users.view_as' => $this->startViewAs(...),
        ];
    }

    private function initialPassword(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->users->newInitialPassword($r->actor, $r->param('user'))->toApi());
    }

    private function startViewAs(ApiRequest $r): ApiResult
    {
        return new ApiResult(201, $this->viewAs->start($r->actor, $r->sessionId, $r->param('user')));
    }

    private function list(ApiRequest $r): ApiResult
    {
        $page = $this->users->list($r->actor, $r->listQuery());
        return new ApiResult(200, ['data' => array_map(static fn (User $u): array => $u->toApi(), $page->items), 'next_cursor' => $page->nextCursor]);
    }

    private function create(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->users->createAccount($r->actor, $r->body)->toApi(), 201);
    }

    private function get(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->users->get($r->actor, $r->param('user'))->toApi());
    }

    private function update(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->users->update($r->actor, $r->param('user'), $r->ifMatchVersion(), $r->body)->toApi());
    }

    private function delete(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->users->delete($r->actor, $r->param('user'))->toApi());
    }

    private function restore(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->users->restore($r->actor, $r->param('user'))->toApi());
    }

    private function preview(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->users->previewHardDelete($r->actor, $r->param('user')));
    }

    private function deletePermanently(ApiRequest $r): ApiResult
    {
        $this->users->hardDelete($r->actor, $r->param('user'), $r->confirmToken());
        return new ApiResult(204, null);
    }

    private function sessions(ApiRequest $r): ApiResult
    {
        $sessions = $this->users->sessions($r->actor, $r->param('user'));
        return new ApiResult(200, ['data' => array_map(static fn (Session $s): array => $s->toApi($r->sessionId), $sessions)]);
    }

    private function revokeSession(ApiRequest $r): ApiResult
    {
        $this->users->revokeSession($r->actor, $r->param('session'), $r->param('user'));
        return new ApiResult(204, null);
    }
}
