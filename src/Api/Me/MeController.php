<?php

declare(strict_types=1);

namespace Mailkern\Api\Me;

use Mailkern\ApiKeys\ApiKeyRepository;
use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Auth\ViewAs;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Time;
use Mailkern\Memberships\MembershipRepository;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\TenantRepository;
use Mailkern\Users\Session;
use Mailkern\Users\UserPictureService;
use Mailkern\Users\UserService;

/** GET /v1/me for every caller, and a signed-in person's own profile and sessions. */
final class MeController
{
    public function __construct(
        private readonly UserService $users,
        private readonly TenantRepository $tenants,
        private readonly ApiKeyRepository $keys,
        private readonly MembershipRepository $memberships,
        private readonly ViewAs $viewAs,
        private readonly ?UserPictureService $pictures = null,
    ) {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'me.get' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->describe($r->actor)),
            'me.update' => $this->update(...),
            'me.choose_password' => $this->choosePassword(...),
            'me.sessions.list' => $this->sessions(...),
            'me.sessions.revoke' => $this->revoke(...),
            'me.view_as_end' => $this->endViewAs(...),
            // The profile picture (work item #737).
            'me.picture.get' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->picturesOrFail()->describe($r->actor) ?? throw Failure::notFound('picture')),
            'me.picture.image' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->picturesOrFail()->image($r->actor)),
            'me.picture.put' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->picturesOrFail()->upload($r->actor, (string) $r->body['image'])),
            'me.picture.delete' => function (ApiRequest $r): ApiResult {
                $this->picturesOrFail()->remove($r->actor);
                return new ApiResult(204, null);
            },
        ];
    }

    private function picturesOrFail(): UserPictureService
    {
        return $this->pictures ?? throw new \LogicException('MeController was built without the picture service.');
    }

    private function endViewAs(ApiRequest $r): ApiResult
    {
        if (!$r->actor->isViewAs() || $r->sessionId === null) {
            throw Failure::conflict('not_viewing_as', 'You are not viewing as anyone.');
        }
        $this->viewAs->end($this->viewAs->idOfSession($r->sessionId) ?? throw Failure::conflict('not_viewing_as', 'You are not viewing as anyone.'), 'returned', $r->actor->ip);
        return new ApiResult(204, null);
    }

    /** @return array<string, mixed> */
    public function describe(Actor $actor): array
    {
        if ($actor->isApiKey()) {
            $tenant = $this->tenants->byId((int) $actor->tenantId) ?? throw Failure::unauthenticated();
            $key = $this->keys->find($actor->publicId, $tenant->id) ?? throw Failure::unauthenticated();
            return ['object' => 'me', 'actor_type' => 'api_key', 'is_operator' => false, 'scopes' => $key->scopes, 'user' => null, 'tenant' => $tenant->toApi(), 'api_key' => $key->toApi($tenant->publicId), 'memberships' => [], 'view_as' => null];
        }
        $user = $this->users->me($actor);
        $memberships = [];
        foreach ($this->memberships->liveTenantsOfUser($user->id) as $m) {
            $memberships[] = ['id' => $m['membership_id'], 'tenant_id' => $m['public_id'], 'tenant_name' => $m['name'], 'role' => $m['role'], 'scopes' => Role::scopes($m['role'])];
        }
        return ['object' => 'me', 'actor_type' => 'user', 'is_operator' => $user->operator, 'scopes' => $user->operator ? Scope::ALL : [], 'user' => $user->toApi(), 'tenant' => null, 'api_key' => null, 'memberships' => $memberships, 'view_as' => $actor->viewAs === null ? null : [
            'id' => $actor->viewAs['id'],
            'operator_id' => $actor->viewAs['operator_public_id'],
            'operator_email' => $actor->viewAs['operator_email'],
            'expires_at' => Time::api($actor->viewAs['expires_at']),
        ]];
    }

    private function update(ApiRequest $r): ApiResult
    {
        $this->users->updateProfile($r->actor, $r->body, $r->sessionId);
        return new ApiResult(200, $this->describe($r->actor));
    }

    private function choosePassword(ApiRequest $r): ApiResult
    {
        $this->users->choosePassword($r->actor, $r->body, $r->sessionId);
        return new ApiResult(200, $this->describe($r->actor));
    }

    private function sessions(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, ['data' => array_map(static fn (Session $s): array => $s->toApi($r->sessionId), $this->users->sessions($r->actor))]);
    }

    private function revoke(ApiRequest $r): ApiResult
    {
        $this->users->revokeSession($r->actor, $r->param('session'));
        return new ApiResult(204, null);
    }
}
