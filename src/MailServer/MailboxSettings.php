<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

/**
 * A mailbox's settings document as stored (work item #2235). Version 0 with no settings: nothing was saved yet, which
 * is not the same as a saved document that is empty (version 1 or higher).
 */
final readonly class MailboxSettings
{
    public function __construct(
        public int $version,
        /** The settings by key. Objects are \stdClass, so an empty one is not mistaken for an empty list. */
        public \stdClass $settings,
        /** The last change, in the database's time; null when nothing was saved yet. */
        public ?string $updatedAt,
    ) {
    }
}
