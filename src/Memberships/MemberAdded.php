<?php

declare(strict_types=1);

namespace Mailkern\Memberships;

/**
 * The outcome of adding a member or of making a new initial password: the membership, and the initial
 * password when one was made. The password is shown once: in clear it exists only in this object and in
 * the response built from it.
 */
final readonly class MemberAdded
{
    public function __construct(public Membership $membership, public ?string $initialPassword)
    {
    }

    /** @return array<string, mixed> the membership, with initial_password when one was made */
    public function toApi(string $tenantPublicId): array
    {
        return $this->membership->toApi($tenantPublicId) + ($this->initialPassword === null ? [] : ['initial_password' => $this->initialPassword]);
    }
}
