<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

/**
 * The providers whose servers a linked account can take by name (work item #1031, slice L1), so a person types only
 * the address and an app password. Each is reached over TLS only. Any other server is typed by hand.
 *
 * Outlook.com is not one yet: Microsoft has been ending password logins (basic authentication) to IMAP and SMTP for
 * personal accounts, so it waits for a sign-in of its own; Microsoft 365 work accounts move over with the import's
 * Microsoft 365 source.
 */
final class LinkedAccountPresets
{
    /**
     * Mailkern itself (work item #1840), first in the list: it has no servers here, as they are looked up from the
     * address (LinkedServersLookup). A client knows it by `lookup: true`.
     */
    public const string MAILKERN = 'mailkern';
    public const string MAILKERN_NAME = 'Mailkern';
    public const string MAILKERN_PASSWORD = 'The mailbox\'s own password, or an app password made for it.';

    public const string GMAIL = 'gmail';
    public const string ICLOUD = 'icloud';
    public const string FASTMAIL = 'fastmail';

    /**
     * The providers with servers of their own, which never change.
     *
     * @var array<string, array{name: string, imap: array{host: string, port: int}, smtp: array{host: string, port: int, security: string}, password: string}>
     */
    public const array ALL = [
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
        return [self::MAILKERN, ...array_keys(self::ALL)];
    }

    /** @return list<array<string, mixed>> the presets as the API shows them */
    public static function toApi(): array
    {
        $out = [['id' => self::MAILKERN, 'object' => 'linked_account_preset', 'name' => self::MAILKERN_NAME, 'lookup' => true, 'auth' => 'password', 'password_help' => self::MAILKERN_PASSWORD]];
        foreach (self::ALL as $id => $preset) {
            $out[] = ['id' => $id, 'object' => 'linked_account_preset', 'name' => $preset['name'], 'imap' => $preset['imap'], 'smtp' => $preset['smtp'], 'auth' => 'password', 'password_help' => $preset['password']];
        }
        return $out;
    }
}
