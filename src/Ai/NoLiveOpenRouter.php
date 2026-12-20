<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ai;

/** OpenRouter in the test environment (APP_ENV=test): every call is refused before a connection. */
final class NoLiveOpenRouter implements OpenRouter
{
    public const string MESSAGE = 'Live OpenRouter calls are switched off in the test environment.';

    public function key(#[\SensitiveParameter] string $key): array
    {
        throw new \RuntimeException(self::MESSAGE);
    }

    public function models(): array
    {
        throw new \RuntimeException(self::MESSAGE);
    }

    public function chat(#[\SensitiveParameter] string $key, string $region, #[\SensitiveParameter] array $request): array
    {
        throw new \RuntimeException(self::MESSAGE);
    }
}
