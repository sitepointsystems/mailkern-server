<?php

declare(strict_types=1);

namespace Mailkern\Users;

use Mailkern\Kernel\Fields;

/**
 * Validation of user input. E-mail addresses are stored lowercased. A password has at least 12 and at
 * most 200 characters and passes PasswordRule (not the address, the name, a repeat or a plain sequence).
 */
final class UserRules
{
    public const int PASSWORD_MIN = PasswordRule::MIN;

    /**
     * A new user. The password may be left out: Mailkern then makes an initial password (work item #334).
     *
     * @param array<string, mixed> $input
     * @return array{email: string, name: string, password?: string, is_operator?: bool, theme?: string}
     */
    public static function forCreate(array $input): array
    {
        $f = (new Fields($input))
            ->only(['email', 'name', 'password', 'is_operator', 'theme'])
            ->email('email', 'E-mail', true)
            ->text('name', 'Name', 1, 120, true)
            ->bool('is_operator', 'Operator')
            ->enum('theme', 'Theme', User::THEMES, false);
        self::password($f, 'password', false);
        /** @var array{email: string, name: string, password?: string, is_operator?: bool, theme?: string} */
        return $f->done();
    }

    /**
     * An operator editing any user.
     *
     * @param array<string, mixed> $input
     * @return array{email?: string, name?: string, password?: string, is_operator?: bool, theme?: string}
     */
    public static function forUpdate(array $input, User $user): array
    {
        $f = (new Fields($input))
            ->only(['email', 'name', 'password', 'is_operator', 'theme'])
            ->email('email', 'E-mail', false)
            ->text('name', 'Name', 1, 120, false)
            ->bool('is_operator', 'Operator')
            ->enum('theme', 'Theme', User::THEMES, false);
        self::password($f, 'password', false, $user);
        /** @var array{email?: string, name?: string, password?: string, is_operator?: bool, theme?: string} */
        return $f->done();
    }

    /**
     * A person editing their own profile: name and theme, and a new password only with the current one.
     *
     * @param array<string, mixed> $input
     * @return array{name?: string, theme?: string, password?: string, current_password?: string}
     */
    public static function forProfile(array $input, User $user): array
    {
        $f = (new Fields($input))
            ->only(['name', 'theme', 'password', 'current_password'])
            ->text('name', 'Name', 1, 120, false)
            ->enum('theme', 'Theme', User::THEMES, false);
        self::password($f, 'password', false, $user);
        if ($f->has('password')) {
            $current = $input['current_password'] ?? null;
            if (!is_string($current) || $current === '') {
                $f->error('current_password', 'required', 'Enter your current password to set a new one.');
            } elseif (!password_verify($current, $user->passwordHash)) {
                $f->error('current_password', 'mismatch', 'The current password is not right.');
            } elseif ($f->valid('password') && password_verify((string) $f->value('password'), $user->passwordHash)) {
                $f->error('password', 'same', 'The new password must be different from the current one.');
            }
        }
        /** @var array{name?: string, theme?: string, password?: string} */
        return $f->done();
    }

    /**
     * A person setting the first password of their account through a set-password link.
     *
     * @param array<string, mixed> $input
     * @return array{password: string}
     */
    public static function forSetPassword(array $input, User $user): array
    {
        $f = (new Fields($input))->only(['password']);
        self::password($f, 'password', true, $user);
        /** @var array{password: string} */
        return $f->done();
    }

    /**
     * A person choosing their own password after signing in with an initial password: the usual rules,
     * and not the initial password itself, which would leave the password someone else saw.
     *
     * @param array<string, mixed> $input
     * @return array{password: string}
     */
    public static function forChosenPassword(array $input, User $user): array
    {
        $f = (new Fields($input))->only(['password']);
        self::password($f, 'password', true, $user);
        if ($f->valid('password') && password_verify((string) $f->value('password'), $user->passwordHash)) {
            $f->error('password', 'same', 'Choose a new password, not the one you were given.');
        }
        /** @var array{password: string} */
        return $f->done();
    }

    private static function password(Fields $f, string $name, bool $required, ?User $user = null): void
    {
        $f->text($name, 'Password', self::PASSWORD_MIN, 200, $required);
        if (!$f->valid($name)) {
            return;
        }
        $problem = PasswordRule::problem((string) $f->value($name), [
            'address' => (string) ($f->value('email') ?? $user?->email ?? ''),
            'name' => (string) ($f->value('name') ?? $user?->name ?? ''),
        ]);
        if ($problem !== null) {
            $f->error($name, 'weak', $problem);
        }
    }
}
