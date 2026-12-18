<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Support;

use Mailkern\MailServer\Extensions\ExtensionSource;
use Mailkern\MailServer\MailServerUnavailable;

/** mk-mail's GET /internal/v1/extensions as a test answers it: the answer set, counted; fail makes it unreachable. */
final class FakeExtensionSource implements ExtensionSource
{
    public int $asked = 0;
    public bool $fail = false;

    /** @param array{status: int, body: array<string, mixed>} $answer */
    public function __construct(public array $answer = ['status' => 200, 'body' => ['api' => '1.2', 'extensions' => []]])
    {
    }

    /** A mail server with none of the extensions: the core alone. */
    public static function none(): self
    {
        return new self();
    }

    /** @param list<array<string, mixed>> $extensions */
    public static function with(array $extensions): self
    {
        return new self(['status' => 200, 'body' => ['api' => '1.2', 'extensions' => $extensions]]);
    }

    public function fetch(): array
    {
        $this->asked++;
        if ($this->fail) {
            throw new MailServerUnavailable('The fake mail server is down.');
        }
        return $this->answer;
    }
}
