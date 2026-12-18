<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

/**
 * The import sources this installation has, by kind. KINDS is every kind the API knows; a kind without a source here
 * is answered 503 source_unavailable. Microsoft 365 (Microsoft Graph, slice I3) signs in with a device code
 * (MailImportSource); any other server over IMAP (slice I5) takes a user name and a password, which mk-mail checks
 * first (ImapAccountCheck, withImap). Both are there when mk-mail's internal API is set (Services::mailImportSources);
 * tests put fakes in their place (Services::useMailImportSources).
 */
final class MailImportSources
{
    public const string MICROSOFT_365 = 'microsoft_365';
    public const string IMAP = 'imap';

    public const array KINDS = [self::MICROSOFT_365, self::IMAP];

    /** The kinds that sign in with a device code. */
    public const array SIGN_IN_KINDS = [self::MICROSOFT_365];

    /** @var array<string, MailImportSource> */
    private array $sources = [];

    private ?ImapAccountCheck $imap = null;

    public function __construct(MailImportSource ...$sources)
    {
        foreach ($sources as $source) {
            if (!in_array($source->kind(), self::SIGN_IN_KINDS, true)) {
                throw new \InvalidArgumentException("Unknown import source kind {$source->kind()}.");
            }
            $this->sources[$source->kind()] = $source;
        }
    }

    /** These sources, and imports over IMAP checked by $check. */
    public function withImap(ImapAccountCheck $check): self
    {
        $copy = clone $this;
        $copy->imap = $check;
        return $copy;
    }

    public function get(string $kind): ?MailImportSource
    {
        return $this->sources[$kind] ?? null;
    }

    /** The check of an IMAP account, null when imports over IMAP are not available here. */
    public function imap(): ?ImapAccountCheck
    {
        return $this->imap;
    }
}
