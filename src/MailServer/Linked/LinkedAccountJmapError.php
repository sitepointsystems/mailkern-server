<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

/**
 * A JMAP error of the linked accounts' methods (#1060): a method error (RFC 8620, 3.6.2) or a SetError (5.3), by its
 * type, with the properties it names, its description for people (never the password) and, for rateLimit, the seconds
 * until it may be tried again.
 */
final class LinkedAccountJmapError extends \RuntimeException
{
    /** @param list<string> $properties */
    public function __construct(
        public readonly string $type,
        public readonly string $description = '',
        public readonly array $properties = [],
        public readonly ?int $retryAfter = null,
    ) {
        parent::__construct($type);
    }

    /** @return array<string, mixed> the error as JMAP sends it */
    public function toJmap(): array
    {
        $out = ['type' => $this->type];
        if ($this->properties !== []) {
            $out['properties'] = $this->properties;
        }
        if ($this->description !== '') {
            $out['description'] = $this->description;
        }
        if ($this->retryAfter !== null) {
            $out['retryAfter'] = $this->retryAfter;
        }
        return $out;
    }
}
