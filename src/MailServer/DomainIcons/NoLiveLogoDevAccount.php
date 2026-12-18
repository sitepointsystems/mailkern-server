<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\DomainIcons;

/** logo.dev in the test environment (APP_ENV=test): every call is refused before a connection. */
final class NoLiveLogoDevAccount implements LogoDevAccount
{
    public const string MESSAGE = 'Live logo.dev calls are switched off in the test environment.';

    public function get(#[\SensitiveParameter] string $key): array
    {
        throw new \RuntimeException(self::MESSAGE);
    }

    public function checkPublishable(#[\SensitiveParameter] string $key): array
    {
        throw new \RuntimeException(self::MESSAGE);
    }
}
