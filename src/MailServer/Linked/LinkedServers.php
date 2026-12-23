<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\MailServer\ClientSetup\ClientServers;

/**
 * The servers looked up for a Mailkern address (work item #1840, LinkedServersLookup): the IMAP and the SMTP server,
 * and where they came from. HERE is this installation itself.
 *
 * An account on this installation keeps no copy of its servers: its row holds an empty host and port 0 (isHere), and
 * every read fills in the servers of now (ofHere), so a change of MAILSERVER_CLIENT_HOST or a port reaches it.
 */
final readonly class LinkedServers
{
    public const string HERE = 'here';
    public const string AUTOCONFIG = 'autoconfig';
    public const string SRV = 'srv';

    /** Shown for an account on this installation while MAILSERVER_CLIENT_HOST is empty: a name that never resolves. */
    public const string UNSET_HOST = 'not-set.invalid';

    /** What the row of an account on this installation holds in place of its servers. */
    public const array NOT_KEPT = ['imap_host' => '', 'imap_port' => 0, 'smtp_host' => '', 'smtp_port' => 0, 'smtp_security' => 'tls'];

    /**
     * @param array{host: string, port: int} $imap
     * @param array{host: string, port: int, security: string} $smtp
     */
    public function __construct(public string $source, public array $imap, public array $smtp)
    {
    }

    public function here(): bool
    {
        return $this->source === self::HERE;
    }

    /** Whether a row's account is on this installation. @param array<string, mixed> $row */
    public static function isHere(array $row): bool
    {
        return $row['imap_host'] === '';
    }

    /** This installation's servers, as a linked account uses them now. */
    public static function ofHere(?ClientServers $here): self
    {
        $host = $here->host ?? self::UNSET_HOST;
        return new self(
            self::HERE,
            ['host' => $host, 'port' => $here->imapsPort ?? ClientServers::DEFAULT_IMAPS_PORT],
            ['host' => $host, 'port' => $here->submissionsPort ?? ClientServers::DEFAULT_SUBMISSIONS_PORT, 'security' => 'tls'],
        );
    }
}
