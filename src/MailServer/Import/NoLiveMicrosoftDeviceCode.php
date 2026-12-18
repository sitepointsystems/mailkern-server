<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

/** Microsoft's device code endpoint in the test environment (APP_ENV=test): every call is refused before a connection. */
final class NoLiveMicrosoftDeviceCode implements MicrosoftDeviceCode
{
    public const string MESSAGE = 'Live calls to Microsoft are switched off in the test environment.';

    public function ask(Microsoft365App $app): array
    {
        throw new \RuntimeException(self::MESSAGE);
    }
}
