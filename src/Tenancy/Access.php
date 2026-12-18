<?php

declare(strict_types=1);

namespace Mailkern\Tenancy;

use Mailkern\Kernel\Failure;

/** The reach checks every service makes before it touches a row. */
final class Access
{
    public static function requireOperator(Actor $actor): void
    {
        if (!$actor->operator) {
            throw Failure::forbidden('operator_required', 'Only platform operators can do this.');
        }
    }

    public static function requireUser(Actor $actor): int
    {
        return $actor->userId() ?? throw Failure::forbidden('user_required', 'Only a signed-in person can do this, not an API key.');
    }

    /** Another tenant's rows do not exist for this actor: 404, never 403, so ids cannot be probed. */
    public static function requireTenant(Actor $actor, int $tenantId, string $what): void
    {
        if (!$actor->reachesTenant($tenantId)) {
            throw Failure::notFound($what);
        }
    }

    /** The scope in the tenant: an API key's own scope, or the scope of a member's role in $tenantId. */
    public static function requireScope(Actor $actor, string $scope, ?int $tenantId = null): void
    {
        if (!$actor->hasScope($scope, $tenantId)) {
            throw Failure::forbidden('missing_scope', $actor->isApiKey()
                ? "This needs the scope \"$scope\", which the API key does not hold."
                : "This needs the scope \"$scope\", which your role in this tenant does not include.");
        }
    }
}
