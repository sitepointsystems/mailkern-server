<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

/**
 * What an approved sign-in gives: the refresh token (sealed at once, never logged) and the source account it reads,
 * its address as the source names it (null when the source does not say).
 */
final readonly class MailImportGrant
{
    public function __construct(
        #[\SensitiveParameter] public string $refreshToken,
        public ?string $account,
    ) {
        if ($refreshToken === '') {
            throw new \InvalidArgumentException('A grant has a refresh token.');
        }
    }

    /** @return array<string, mixed> never the token */
    public function __debugInfo(): array
    {
        return ['refreshToken' => '[sealed]', 'account' => $this->account];
    }
}
