<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

/**
 * The providers whose servers a linked account can take by name (work item #1031, slice L1), so a person types only
 * the address and an app password. Each is reached over TLS only. Any other server is typed by hand.
 *
 * Mailkern itself has no fixed servers (work item #1840): they depend on the address, and LinkedAccountServers finds
 * them. Its entry has `servers: lookup` in their place, so a client knows it needs no more than the address and the
 * password.
 *
 * Outlook.com is not one yet: Microsoft has been ending password logins (basic authentication) to IMAP and SMTP for
 * personal accounts, so it waits for a sign-in of its own; Microsoft 365 work accounts move over with the import's
 * Microsoft 365 source.
 */
final class LinkedAccountPresets
{
    public const string MAILKERN = 'mailkern';
    public const string GMAIL = 'gmail';
    public const string ICLOUD = 'icloud';
    public const string FASTMAIL = 'fastmail';

    /** The mark of a preset whose servers are found from the address. */
    public const string LOOKUP = 'lookup';

    /**
     * @var array<string, array{name: string, servers?: string, imap?: array{host: string, port: int}, smtp?: array{host: string, port: int, security: string}, password: string}>
     */
    public const array ALL = [
        self::MAILKERN => [
            'name' => 'Mailkern',
            'servers' => self::LOOKUP,
            'password' => 'The mailbox\'s own password, or an app password made for it.',
        ],
        self::GMAIL => [
            'name' => 'Gmail',
            'imap' => ['host' => 'imap.gmail.com', 'port' => 993],
            'smtp' => ['host' => 'smtp.gmail.com', 'port' => 465, 'security' => 'tls'],
            'password' => 'An app password: turn on 2-Step Verification in the Google account, then make one under Security, App passwords. The account\'s own password does not work.',
        ],
        self::ICLOUD => [
            'name' => 'iCloud Mail',
            'imap' => ['host' => 'imap.mail.me.com', 'port' => 993],
            'smtp' => ['host' => 'smtp.mail.me.com', 'port' => 587, 'security' => 'starttls'],
            'password' => 'An app-specific password: make one at account.apple.com under Sign-In and Security, App-Specific Passwords. The Apple Account\'s own password does not work.',
        ],
        self::FASTMAIL => [
            'name' => 'Fastmail',
            'imap' => ['host' => 'imap.fastmail.com', 'port' => 993],
            'smtp' => ['host' => 'smtp.fastmail.com', 'port' => 465, 'security' => 'tls'],
            'password' => 'An app password with IMAP and SMTP access: make one in Fastmail\'s Settings, Privacy & Security, Manage app passwords and access.',
        ],
    ];

    /** @return list<string> */
    public static function ids(): array
    {
        return array_keys(self::ALL);
    }

    /** @return array<string, mixed> a preset's servers as a client is told them: imap and smtp, or servers: lookup */
    public static function servers(string $id): array
    {
        return array_intersect_key(self::ALL[$id], ['servers' => true, 'imap' => true, 'smtp' => true]);
    }

    /** @return list<array<string, mixed>> the presets as the API shows them */
    public static function toApi(): array
    {
        $out = [];
        foreach (self::ALL as $id => $preset) {
            $out[] = ['id' => $id, 'object' => 'linked_account_preset', 'name' => $preset['name']] + self::servers($id) + ['auth' => 'password', 'password_help' => $preset['password']];
        }
        return $out;
    }
}
