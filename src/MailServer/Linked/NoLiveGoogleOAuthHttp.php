<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

/** Google's token endpoint in the test environment (APP_ENV=test): every call is refused before a connection. */
final class NoLiveGoogleOAuthHttp implements GoogleOAuthHttp
{
    public const string MESSAGE = 'Live Google OAuth calls are switched off in the test environment.';

    public function post(string $url, #[\SensitiveParameter] array $form): array
    {
        throw new \RuntimeException(self::MESSAGE);
    }
}
