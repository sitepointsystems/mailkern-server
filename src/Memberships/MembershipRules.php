<?php

declare(strict_types=1);

namespace Mailkern\Memberships;

use Mailkern\Kernel\Fields;
use Mailkern\Tenancy\Role;

/**
 * Validation of membership input: the e-mail address (only when adding), a role, and a name for an
 * account that does not exist yet. A member is added by e-mail because people who are not operators
 * cannot list users.
 */
final class MembershipRules
{
    /**
     * The name is only used when the address has no account yet; MembershipService::add requires it then.
     *
     * @param array<string, mixed> $input
     * @return array{email: string, role: string, name?: string}
     */
    public static function forCreate(array $input): array
    {
        if (array_key_exists('name', $input) && ($input['name'] === null || (is_string($input['name']) && trim($input['name']) === ''))) {
            unset($input['name']); // an empty name field means "not given"
        }
        $clean = (new Fields($input))
            ->only(['email', 'role', 'name'])
            ->email('email', 'E-mail', true)
            ->enum('role', 'Role', Role::ALL, false)
            ->text('name', 'Name', 1, 120, false)
            ->done();
        $out = ['email' => $clean['email'], 'role' => $clean['role'] ?? Role::MEMBER];
        if (isset($clean['name'])) {
            $out['name'] = $clean['name'];
        }
        /** @var array{email: string, role: string, name?: string} */
        return $out;
    }

    /**
     * @param array<string, mixed> $input
     * @return array{role?: string}
     */
    public static function forUpdate(array $input): array
    {
        /** @var array{role?: string} */
        return (new Fields($input))
            ->only(['role'])
            ->enum('role', 'Role', Role::ALL, false)
            ->done();
    }
}
