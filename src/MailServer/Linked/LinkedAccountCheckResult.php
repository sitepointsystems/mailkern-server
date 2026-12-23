<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\MailServer\OutboundProbes;

/**
 * What a connection test of a linked account found, for its IMAP and its SMTP server: each is "ok", "unreachable"
 * (the server could not be reached now) or the reason the server refused (REASONS). Holds no password.
 */
final readonly class LinkedAccountCheckResult
{
    public const string OK = 'ok';
    public const string UNREACHABLE = 'unreachable';

    /** check_failed: any failure but address_refused on a port other than the usual ones (OutboundProbes, #1054). */
    public const array REASONS = ['sign_in_refused', 'certificate_refused', 'tls_unavailable', 'address_refused', 'check_failed'];

    /** What each outcome says to a person, by server. */
    private const array SAID = [
        'ok' => 'The %s server took the login.',
        'unreachable' => 'The %s server could not be reached from the mail server. Check the host and the port, or try again in a minute.',
        'sign_in_refused' => 'The %s server refused the login: check the user name and the password (an app password, where the provider has them).',
        'certificate_refused' => 'The %s server\'s certificate is not valid for its host name. A linked account connects only to a server with a valid certificate.',
        'tls_unavailable' => 'The %s server does not speak TLS on that port (or, with starttls, does not offer it). A linked account connects over TLS only.',
        'address_refused' => 'The %s server\'s host is not on the internet (a private or local address). A linked account does not connect there.',
        'check_failed' => 'The %s server did not take the login on that port. On a port other than the usual ones the check does not say why (not reached, no TLS, a certificate for another name or a refused login): check the host, the port and the password.',
    ];

    /** The outcome of each server as it is told (OutboundProbes::told): another port's failures are one. */
    public function told(int $imapPort, int $smtpPort): self
    {
        return new self(
            OutboundProbes::told(OutboundProbes::IMAP, $imapPort, $this->imap, self::OK),
            OutboundProbes::told(OutboundProbes::SMTP, $smtpPort, $this->smtp, self::OK),
        );
    }

    /**
     * The same outcome, naming the servers of a preset whose servers are looked up (#1840): where they came from and
     * what they are, or null for this installation's own.
     *
     * @param array<string, mixed>|null $servers
     */
    public function withServers(?array $servers): self
    {
        return new self($this->imap, $this->smtp, ['servers' => $servers]);
    }

    /** @param array{servers?: array<string, mixed>|null} $lookedUp */
    public function __construct(public string $imap, public string $smtp, private array $lookedUp = [])
    {
        foreach ([$imap, $smtp] as $outcome) {
            if (!self::known($outcome)) {
                throw new \InvalidArgumentException("Unknown check outcome $outcome.");
            }
        }
    }

    public static function known(string $outcome): bool
    {
        return $outcome === self::OK || $outcome === self::UNREACHABLE || in_array($outcome, self::REASONS, true);
    }

    public function ok(): bool
    {
        return $this->imap === self::OK && $this->smtp === self::OK;
    }

    /** @return array{state: string, reason: ?string, message: string} one half as the API shows it */
    public static function part(string $outcome, string $server): array
    {
        $state = in_array($outcome, self::REASONS, true) ? 'refused' : $outcome;
        return ['state' => $state, 'reason' => $state === 'refused' ? $outcome : null, 'message' => sprintf(self::SAID[$outcome], $server)];
    }

    /** @return array<string, mixed> */
    public function toApi(): array
    {
        return ['object' => 'linked_account_check', 'ok' => $this->ok(), 'imap' => self::part($this->imap, 'IMAP'), 'smtp' => self::part($this->smtp, 'SMTP')] + $this->lookedUp;
    }
}
