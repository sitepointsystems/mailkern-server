<?php

declare(strict_types=1);

namespace Mailkern\Users;

/**
 * The outcome of creating a user or of making a new initial password for one (work item #334): the user,
 * and the initial password when Mailkern made one. The password is shown once: in clear it exists only in
 * this object and in the response built from it, never in a log, an audit event or a later answer.
 */
final readonly class UserCreated
{
    public function __construct(public User $user, public ?string $initialPassword)
    {
    }

    /** @return array<string, mixed> the user, with initial_password when Mailkern made one */
    public function toApi(): array
    {
        return $this->user->toApi() + ($this->initialPassword === null ? [] : ['initial_password' => $this->initialPassword]);
    }
}
