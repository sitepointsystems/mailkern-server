<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\Api;
use Mailkern\Api\ApiResult;
use Mailkern\Tenancy\Actor;
use Mailkern\Users\Session;
use Mailkern\Users\User;

/**
 * The signed-in person for one UI request, and the in-process API client the pages use: every read
 * and every change goes through an API operation as this person, never straight to the database.
 */
final readonly class UiContext
{
    public function __construct(
        public Actor $actor,
        public User $user,
        public Session $session,
        public string $csrf,
        public string $requestId,
        private Api $api,
        /** The page's own path, for the account menu's theme form to come back to (work item #719). */
        public string $path = '/',
        /** The person folded the sidebar away on a wide screen (work item #740): the mk_nav cookie, a display preference only. */
        public bool $navCollapsed = false,
    ) {
    }

    /**
     * The tenants this person reaches as a member, by public id: [public_id => [name, role, is_child, via]]. Empty
     * for operators, who reach every tenant through the Tenants page. A child tenant reached through its parent
     * (slice 12) has the parent's public id in `via`; a tenant the person is a member of itself has null there,
     * so a child's own members are told nothing of its parent.
     *
     * @return array<string, array{name: string, role: string, is_child: bool, via: ?string}>
     */
    public function memberTenants(): array
    {
        $out = [];
        foreach ($this->actor->tenants as $t) {
            $out[$t['public_id']] = ['name' => $t['name'], 'role' => $t['role'], 'is_child' => (bool) ($t['is_child'] ?? false), 'via' => $t['via'] ?? null];
        }
        return $out;
    }

    /**
     * Whether to offer an action that needs $scope in the tenant. Only for showing or hiding
     * controls: the API decides, and refuses whatever the page offers by mistake.
     */
    public function can(?string $scope, ?string $tenantPublicId): bool
    {
        if ($scope === null || $this->actor->operator) {
            return true;
        }
        foreach ($this->actor->tenants as $id => $t) {
            if ($t['public_id'] === $tenantPublicId) {
                return $this->actor->hasScope($scope, $id);
            }
        }
        return false;
    }

    /**
     * @param array<string, string> $params
     * @param array<string, mixed> $query
     * @param array<string, string> $headers
     */
    public function call(string $operationId, array $params = [], array $query = [], mixed $body = null, array $headers = []): ApiResult
    {
        return $this->api->call($this->actor, $operationId, $params, $query, $body, $headers, $this->session->id);
    }
}
