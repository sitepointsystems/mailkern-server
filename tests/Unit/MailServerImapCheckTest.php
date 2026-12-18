<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\MailServer\Import\ImapServerUnreachable;
use Mailkern\MailServer\Import\MailImportRefused;
use Mailkern\MailServer\Import\MailServerImapCheck;
use Mailkern\MailServer\MailboxData;
use Mailkern\Tests\Support\FakeMailboxData;
use PHPUnit\Framework\TestCase;

/**
 * The IMAP account check through mk-mail (M8.5 slice I5, #899): mk-mail's answers become "taken", a refusal with
 * its reason, or "cannot be asked now".
 */
final class MailServerImapCheckTest extends TestCase
{
    private const string PASSWORD = 'imap-app-password-never-shown';

    public function testTheAnswers(): void
    {
        $mk = new FakeMailboxData();
        $check = new MailServerImapCheck($mk);
        self::assertContains(MailServerImapCheck::CHECK, MailboxData::CALLS);

        $mk->answer(MailServerImapCheck::CHECK, 200, ['state' => 'ok', 'reason' => null]);
        $check->check('imap.example.com', 993, 'person@example.com', self::PASSWORD);
        self::assertSame([MailServerImapCheck::CHECK, ['host' => 'imap.example.com', 'port' => 993, 'username' => 'person@example.com', 'password' => self::PASSWORD]], $mk->calls[0]);

        foreach (['sign_in_refused' => 'sign_in_refused', 'certificate_refused' => 'certificate_refused', 'tls_unavailable' => 'tls_unavailable', 'address_refused' => 'address_refused', 'something_new' => 'sign_in_refused'] as $said => $reason) {
            $mk->answer(MailServerImapCheck::CHECK, 200, ['state' => 'refused', 'reason' => $said]);
            self::assertSame($reason, $this->refusal(fn () => $check->check('imap.example.com', 993, 'person', self::PASSWORD)), $said);
        }
        $mk->answer(MailServerImapCheck::CHECK, 422, ['code' => 'invalid']);
        self::assertSame('sign_in_refused', $this->refusal(fn () => $check->check('imap.example.com', 993, 'person', self::PASSWORD)));

        foreach ([[502, ['code' => 'source_unavailable']], [404, ['code' => 'not_found']], [200, ['state' => 'maybe']]] as [$status, $body]) {
            $mk->answer(MailServerImapCheck::CHECK, $status, $body);
            // only the 502 is "the IMAP server could not be reached" (#1054: on another port, told as check_failed)
            self::assertSame($status === 502, $this->assertCannotBeAsked(fn () => $check->check('imap.example.com', 993, 'person', self::PASSWORD)) instanceof ImapServerUnreachable, (string) $status);
        }
        $mk->fail = true;
        self::assertNotInstanceOf(ImapServerUnreachable::class, $this->assertCannotBeAsked(fn () => $check->check('imap.example.com', 993, 'person', self::PASSWORD)));
    }

    private function refusal(\Closure $call): string
    {
        try {
            $call();
        } catch (MailImportRefused $e) {
            self::assertStringNotContainsString(self::PASSWORD, $e->getMessage());
            return $e->reason;
        }
        self::fail('not refused');
    }

    private function assertCannotBeAsked(\Closure $call): \RuntimeException
    {
        try {
            $call();
        } catch (MailImportRefused) {
            self::fail('refused, not "cannot be asked"');
        } catch (\RuntimeException $e) {
            self::assertStringNotContainsString(self::PASSWORD, $e->getMessage());
            return $e;
        }
        self::fail('taken');
    }
}
