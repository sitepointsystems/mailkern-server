<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\Kernel\Clock;
use Mailkern\MailServer\Import\MailImportGrant;
use Mailkern\MailServer\Import\MailImportRefused;
use Mailkern\MailServer\Import\MailImportSignIn;
use Mailkern\MailServer\Import\MailImportSource;
use Mailkern\MailServer\Import\MailImportSources;
use Mailkern\MailServer\Import\Microsoft365App;

/**
 * An import source with no network (M8.5): it stands in for the Microsoft 365 source in tests. Each sign-in gets the
 * next code (FAKE-0001, FAKE-0002, ...) and a random handle; a test then approves, declines or breaks it by its code.
 * Records which handles it was asked about, by code, so a test can tell the handle came back out of its seal intact.
 */
final class FakeMailImportSource implements MailImportSource
{
    public const string URI = 'https://login.example.com/device';

    /** @var array<string, string> code => handle */
    public array $handles = [];

    /** @var array<string, MailImportGrant|MailImportRefused|\RuntimeException> code => what the next poll answers */
    private array $answers = [];

    /** @var list<string> the codes asked about, in order */
    public array $polled = [];

    /** @var array<string, ?Microsoft365App> code => the app its sign-in was started with (#1095) */
    public array $apps = [];

    /** @var list<?Microsoft365App> the app of each poll, as $polled */
    public array $polledApps = [];

    /** @var array<string, bool> code => whether its sign-in asked for the Online Archive (#1117) */
    public array $archives = [];

    /** @var list<bool> whether each poll asked for the Online Archive, as $polled */
    public array $polledArchives = [];

    /** @var array<string, bool> code => whether its sign-in asked for the contacts (#1147) */
    public array $contacts = [];

    /** @var list<bool> whether each poll asked for the contacts, as $polled */
    public array $polledContacts = [];

    /** @var array<string, bool> code => whether its sign-in asked for the calendars (#1697) */
    public array $calendars = [];

    /** @var list<bool> whether each poll asked for the calendars, as $polled */
    public array $polledCalendars = [];

    /** @var array<string, bool> code => whether its sign-in asked for the notes (#1697) */
    public array $notes = [];

    /** @var list<bool> whether each poll asked for the notes, as $polled */
    public array $polledNotes = [];

    /** @var array<string, ?string> code => the shared mailbox its sign-in was for (#1855) */
    public array $mailboxes = [];

    /** @var list<?string> the shared mailbox of each poll, as $polled */
    public array $polledMailboxes = [];

    public ?MailImportRefused $refuseToBegin = null;

    public int $expiresInSeconds = 900;

    public function __construct(private readonly Clock $clock)
    {
    }

    public static function sources(self $source): MailImportSources
    {
        return new MailImportSources($source);
    }

    public function kind(): string
    {
        return MailImportSources::MICROSOFT_365;
    }

    public function beginSignIn(?Microsoft365App $app, bool $archive = false, bool $contacts = false, bool $calendar = false, bool $notes = false, ?string $mailbox = null): MailImportSignIn
    {
        if ($this->refuseToBegin !== null) {
            throw $this->refuseToBegin;
        }
        $code = sprintf('FAKE-%04d', count($this->handles) + 1);
        $this->apps[$code] = $app;
        $this->archives[$code] = $archive;
        $this->contacts[$code] = $contacts;
        $this->calendars[$code] = $calendar;
        $this->notes[$code] = $notes;
        $this->mailboxes[$code] = $mailbox;
        $this->handles[$code] = 'device-' . bin2hex(random_bytes(16));
        return new MailImportSignIn($code, self::URI, $this->clock->now()->modify("+{$this->expiresInSeconds} seconds"), $this->handles[$code]);
    }

    public function pollSignIn(#[\SensitiveParameter] string $handle, ?Microsoft365App $app, bool $archive = false, bool $contacts = false, bool $calendar = false, bool $notes = false, ?string $mailbox = null): ?MailImportGrant
    {
        $code = array_search($handle, $this->handles, true);
        if ($code === false) {
            throw new MailImportRefused('sign_in_refused', 'The source does not know this sign-in.');
        }
        $this->polled[] = $code;
        $this->polledApps[] = $app;
        $this->polledArchives[] = $archive;
        $this->polledContacts[] = $contacts;
        $this->polledCalendars[] = $calendar;
        $this->polledNotes[] = $notes;
        $this->polledMailboxes[] = $mailbox;
        $answer = $this->answers[$code] ?? null;
        if ($answer instanceof \Throwable) {
            throw $answer;
        }
        return $answer;
    }

    public function approve(string $code, #[\SensitiveParameter] string $refreshToken, ?string $account): void
    {
        $this->answers[$code] = new MailImportGrant($refreshToken, $account);
    }

    public function decline(string $code): void
    {
        $this->answers[$code] = new MailImportRefused('sign_in_declined', 'The person declined the sign-in.');
    }

    /** #1117: Microsoft answers that an administrator of the organisation has to consent first. */
    public function needsAdminConsent(string $code): void
    {
        $this->answers[$code] = new MailImportRefused('admin_consent_required', 'An administrator has to consent first.');
    }

    /** The source cannot be reached: the next poll fails as a network error would. */
    public function unreachable(string $code): void
    {
        $this->answers[$code] = new \RuntimeException('The source cannot be reached.');
    }
}
