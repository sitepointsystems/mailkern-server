<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Kernel\FrozenClock;
use Mailkern\MailServer\Import\MailImportRefused;
use Mailkern\MailServer\Import\MailServerMicrosoft365Source;
use Mailkern\MailServer\Import\Microsoft365App;
use Mailkern\Tests\Support\FakeMailboxData;
use PHPUnit\Framework\TestCase;

/**
 * The Microsoft 365 source's sign-in through mk-mail (M8.5 slice I3, #897): the answers of mk-mail's sign-in calls
 * become a sign-in, a grant, "not yet", a refusal with its reason, or "ask again later".
 */
final class MailServerMicrosoft365SourceTest extends TestCase
{
    private const string HANDLE = 'dc-example-device-code';
    private const string REFRESH = 'rt-example-refresh-token';

    public function testASignInStartsAndIsApproved(): void
    {
        $mk = new FakeMailboxData();
        $clock = new FrozenClock(new \DateTimeImmutable('2026-12-12 12:00:00 UTC'));
        $source = new MailServerMicrosoft365Source($mk, $clock);
        $mk->answer(MailServerMicrosoft365Source::SIGN_IN, 201, ['user_code' => 'ABCD-EFGH', 'verification_uri' => 'https://microsoft.com/devicelogin', 'expires_in' => 900, 'interval' => 5, 'handle' => self::HANDLE]);
        $in = $source->beginSignIn(null);
        self::assertSame(['ABCD-EFGH', 'https://microsoft.com/devicelogin', '2026-12-12 12:15:00', self::HANDLE], [$in->userCode, $in->verificationUri, $in->expiresAt->format('Y-m-d H:i:s'), $in->handle]);

        $mk->answer(MailServerMicrosoft365Source::POLL, 200, ['state' => 'pending', 'refresh_token' => null, 'account' => null]);
        self::assertNull($source->pollSignIn(self::HANDLE, null));
        $mk->answer(MailServerMicrosoft365Source::POLL, 200, ['state' => 'approved', 'refresh_token' => self::REFRESH, 'account' => 'person@source.example']);
        $grant = $source->pollSignIn(self::HANDLE, null);
        self::assertSame([self::REFRESH, 'person@source.example'], [$grant?->refreshToken, $grant?->account]);
        self::assertSame([MailServerMicrosoft365Source::POLL, ['handle' => self::HANDLE]], $mk->calls[2]);
        $mk->answer(MailServerMicrosoft365Source::POLL, 200, ['state' => 'approved', 'refresh_token' => self::REFRESH, 'account' => null]);
        self::assertNull($source->pollSignIn(self::HANDLE, null)?->account);
    }

    /** #1095: the tenant's own app goes with both calls; without one, neither names an app and mk-mail uses its own. */
    public function testTheTenantsAppGoesWithEachCall(): void
    {
        $mk = new FakeMailboxData();
        $source = new MailServerMicrosoft365Source($mk, new FrozenClock(new \DateTimeImmutable('2026-12-14 12:00:00 UTC')));
        for ($i = 0; $i < 2; $i++) {
            $mk->answer(MailServerMicrosoft365Source::SIGN_IN, 201, ['user_code' => 'ABCD-EFGH', 'verification_uri' => 'https://microsoft.com/devicelogin', 'expires_in' => 900, 'interval' => 5, 'handle' => self::HANDLE]);
        }
        $mk->answer(MailServerMicrosoft365Source::POLL, 200, ['state' => 'pending', 'refresh_token' => null, 'account' => null]);
        $app =new Microsoft365App('11111111-2222-3333-4444-555555555555', null);
        $source->beginSignIn($app);
        $source->pollSignIn(self::HANDLE, $app);
        $source->beginSignIn(null);
        $wire = ['client_id' => '11111111-2222-3333-4444-555555555555', 'tenant' => null];
        self::assertSame([
            [MailServerMicrosoft365Source::SIGN_IN, ['app' => $wire]],
            [MailServerMicrosoft365Source::POLL, ['handle' => self::HANDLE, 'app' => $wire]],
            [MailServerMicrosoft365Source::SIGN_IN, []],
        ], $mk->calls);
    }

    /** #1117: an import with the Online Archive says so in both calls; without it the calls are as before (above). */
    public function testTheArchiveGoesWithEachCallOnlyWhenAsked(): void
    {
        $mk = new FakeMailboxData();
        $source = new MailServerMicrosoft365Source($mk, new FrozenClock(new \DateTimeImmutable('2026-12-18 12:00:00 UTC')));
        $mk->answer(MailServerMicrosoft365Source::SIGN_IN, 201, ['user_code' => 'ABCD-EFGH', 'verification_uri' => 'https://microsoft.com/devicelogin', 'expires_in' => 900, 'interval' => 5, 'handle' => self::HANDLE]);
        $mk->answer(MailServerMicrosoft365Source::POLL, 200, ['state' => 'pending', 'refresh_token' => null, 'account' => null]);
        $app = new Microsoft365App('11111111-2222-3333-4444-555555555555', null);
        $source->beginSignIn($app, true);
        $source->pollSignIn(self::HANDLE, null, true);
        self::assertSame([
            [MailServerMicrosoft365Source::SIGN_IN, ['app' => ['client_id' => '11111111-2222-3333-4444-555555555555', 'tenant' => null], 'archive' => true]],
            [MailServerMicrosoft365Source::POLL, ['handle' => self::HANDLE, 'archive' => true]],
        ], $mk->calls);
    }

    /** #1147 S4: an import with the contacts says so in both calls, with the archive or without; without it the calls are as before. */
    public function testTheContactsGoWithEachCallOnlyWhenAsked(): void
    {
        $mk = new FakeMailboxData();
        $source = new MailServerMicrosoft365Source($mk, new FrozenClock(new \DateTimeImmutable('2026-12-20 12:00:00 UTC')));
        for ($i = 0; $i < 3; $i++) {
            $mk->answer(MailServerMicrosoft365Source::SIGN_IN, 201, ['user_code' => 'ABCD-EFGH', 'verification_uri' => 'https://microsoft.com/devicelogin', 'expires_in' => 900, 'interval' => 5, 'handle' => self::HANDLE]);
        }
        $mk->answer(MailServerMicrosoft365Source::POLL, 200, ['state' => 'pending', 'refresh_token' => null, 'account' => null]);
        $source->beginSignIn(null, false, true);
        $source->pollSignIn(self::HANDLE, null, false, true);
        $source->beginSignIn(null, true, true);
        $source->beginSignIn(null, false, false);
        self::assertSame([
            [MailServerMicrosoft365Source::SIGN_IN, ['contacts' => true]],
            [MailServerMicrosoft365Source::POLL, ['handle' => self::HANDLE, 'contacts' => true]],
            [MailServerMicrosoft365Source::SIGN_IN, ['archive' => true, 'contacts' => true]],
            [MailServerMicrosoft365Source::SIGN_IN, []],
        ], $mk->calls);
    }

    /** #1697 S4: so does an import with the calendars, each kind by itself. */
    public function testTheCalendarGoesWithEachCallOnlyWhenAsked(): void
    {
        $mk = new FakeMailboxData();
        $source = new MailServerMicrosoft365Source($mk, new FrozenClock(new \DateTimeImmutable('2026-12-22 12:00:00 UTC')));
        for ($i = 0; $i < 2; $i++) {
            $mk->answer(MailServerMicrosoft365Source::SIGN_IN, 201, ['user_code' => 'ABCD-EFGH', 'verification_uri' => 'https://microsoft.com/devicelogin', 'expires_in' => 900, 'interval' => 5, 'handle' => self::HANDLE]);
        }
        $mk->answer(MailServerMicrosoft365Source::POLL, 200, ['state' => 'pending', 'refresh_token' => null, 'account' => null]);
        $source->beginSignIn(null, false, false, true);
        $source->pollSignIn(self::HANDLE, null, false, true, true);
        $source->beginSignIn(null, true, true, true);
        self::assertSame([
            [MailServerMicrosoft365Source::SIGN_IN, ['calendar' => true]],
            [MailServerMicrosoft365Source::POLL, ['handle' => self::HANDLE, 'contacts' => true, 'calendar' => true]],
            [MailServerMicrosoft365Source::SIGN_IN, ['archive' => true, 'contacts' => true, 'calendar' => true]],
        ], $mk->calls);
    }

    /** #1697 S2b: and an import with the notes. */
    public function testTheNotesGoWithEachCallOnlyWhenAsked(): void
    {
        $mk = new FakeMailboxData();
        $source = new MailServerMicrosoft365Source($mk, new FrozenClock(new \DateTimeImmutable('2026-12-22 12:00:00 UTC')));
        $mk->answer(MailServerMicrosoft365Source::SIGN_IN, 201, ['user_code' => 'ABCD-EFGH', 'verification_uri' => 'https://microsoft.com/devicelogin', 'expires_in' => 900, 'interval' => 5, 'handle' => self::HANDLE]);
        $mk->answer(MailServerMicrosoft365Source::POLL, 200, ['state' => 'pending', 'refresh_token' => null, 'account' => null]);
        $source->beginSignIn(null, false, false, false, true);
        $source->pollSignIn(self::HANDLE, null, true, true, true, true);
        self::assertSame([
            [MailServerMicrosoft365Source::SIGN_IN, ['notes' => true]],
            [MailServerMicrosoft365Source::POLL, ['handle' => self::HANDLE, 'archive' => true, 'contacts' => true, 'calendar' => true, 'notes' => true]],
        ], $mk->calls);
    }

    /** #1855: and an import of a shared mailbox, by its address. */
    public function testTheSharedMailboxGoesWithEachCallOnlyWhenAsked(): void
    {
        $mk = new FakeMailboxData();
        $source = new MailServerMicrosoft365Source($mk, new FrozenClock(new \DateTimeImmutable('2026-12-23 12:00:00 UTC')));
        $mk->answer(MailServerMicrosoft365Source::SIGN_IN, 201, ['user_code' => 'ABCD-EFGH', 'verification_uri' => 'https://microsoft.com/devicelogin', 'expires_in' => 900, 'interval' => 5, 'handle' => self::HANDLE]);
        $mk->answer(MailServerMicrosoft365Source::POLL, 200, ['state' => 'pending', 'refresh_token' => null, 'account' => null]);
        $source->beginSignIn(null, mailbox: 'support@example.com');
        $source->pollSignIn(self::HANDLE, null, mailbox: 'support@example.com');
        self::assertSame([
            [MailServerMicrosoft365Source::SIGN_IN, ['mailbox' => 'support@example.com']],
            [MailServerMicrosoft365Source::POLL, ['handle' => self::HANDLE, 'mailbox' => 'support@example.com']],
        ], $mk->calls);
    }

    /** #1117: mk-mail's consent_required is the reason admin_consent_required, in words that say what to do. */
    public function testAnAdministratorsConsentIsExplained(): void
    {
        $mk = new FakeMailboxData();
        $source = new MailServerMicrosoft365Source($mk, new FrozenClock(new \DateTimeImmutable('2026-12-18 12:00:00 UTC')));
        foreach ([true, false] as $archive) {
            $mk->answer(MailServerMicrosoft365Source::POLL, 200, ['state' => 'consent_required', 'refresh_token' => null, 'account' => null]);
            try {
                $source->pollSignIn(self::HANDLE, null, $archive);
                self::fail('no refusal');
            } catch (MailImportRefused $e) {
                self::assertSame('admin_consent_required', $e->reason);
                self::assertStringContainsString('administrator', $e->getMessage());
                self::assertStringContainsString('admin consent', $e->getMessage());
                self::assertSame($archive, str_contains($e->getMessage(), 'User.Read.All'));
                self::assertSame($archive, str_contains($e->getMessage(), 'without "Include the Online Archive"'));
            }
        }
    }

    public function testRefusals(): void
    {
        $mk = new FakeMailboxData();
        $source = new MailServerMicrosoft365Source($mk, new FrozenClock(new \DateTimeImmutable('2026-12-12 12:00:00 UTC')));
        foreach (['declined' => 'sign_in_declined', 'expired' => 'sign_in_expired', 'refused' => 'sign_in_refused', 'other' => 'sign_in_refused'] as $state => $reason) {
            $mk->answer(MailServerMicrosoft365Source::POLL, 200, ['state' => $state, 'refresh_token' => null, 'account' => null]);
            self::assertSame($reason, $this->refusal(fn () => $source->pollSignIn(self::HANDLE, null)), $state);
        }
        $mk->answer(MailServerMicrosoft365Source::POLL, 200, ['state' => 'approved', 'refresh_token' => '', 'account' => null]);
        self::assertSame('sign_in_refused', $this->refusal(fn () => $source->pollSignIn(self::HANDLE, null)));
        // mk-mail without its Entra app
        $mk->answer(MailServerMicrosoft365Source::SIGN_IN, 503, ['code' => 'not_configured']);
        self::assertSame('sign_in_refused', $this->refusal(fn () => $source->beginSignIn(null)));
        $mk->answer(MailServerMicrosoft365Source::POLL, 503, ['code' => 'not_configured']);
        self::assertSame('sign_in_refused', $this->refusal(fn () => $source->pollSignIn(self::HANDLE, null)));
        // a start that cannot be used
        $mk->answer(MailServerMicrosoft365Source::SIGN_IN, 201, ['user_code' => 'no spaces allowed', 'verification_uri' => 'https://microsoft.com/devicelogin', 'expires_in' => 900, 'handle' => self::HANDLE]);
        self::assertSame('sign_in_refused', $this->refusal(fn () => $source->beginSignIn(null)));
        $mk->answer(MailServerMicrosoft365Source::SIGN_IN, 502, ['code' => 'source_unavailable']);
        self::assertSame('sign_in_refused', $this->refusal(fn () => $source->beginSignIn(null)));
    }

    /** #1086: a start Microsoft refuses names the likely cause, the tenant setting, not only "try again". */
    public function testAStartMicrosoftRefusesNamesTheTenantSetting(): void
    {
        $mk = new FakeMailboxData();
        $source = new MailServerMicrosoft365Source($mk, new FrozenClock(new \DateTimeImmutable('2026-12-15 12:00:00 UTC')));
        $mk->answer(MailServerMicrosoft365Source::SIGN_IN, 502, ['code' => 'source_unavailable']);
        try {
            $source->beginSignIn(null);
            self::fail('no refusal');
        } catch (MailImportRefused $e) {
            self::assertSame('sign_in_refused', $e->reason);
            self::assertStringContainsString('MK_MAIL_M365_TENANT', $e->getMessage());
            self::assertStringContainsString('Directory (tenant) ID', $e->getMessage());
            self::assertStringContainsString('Import sources', $e->getMessage());
        }
        // with the company's own app, its Test names the cause
        $mk->answer(MailServerMicrosoft365Source::SIGN_IN, 502, ['code' => 'source_unavailable']);
        try {
            $source->beginSignIn(new Microsoft365App('00000000-0000-0000-0000-0000000000a1', 'example.com'));
            self::fail('no refusal');
        } catch (MailImportRefused $e) {
            self::assertStringContainsString('Test the app under Import sources', $e->getMessage());
            self::assertStringNotContainsString('MK_MAIL_M365_TENANT', $e->getMessage());
        }
    }

    public function testAMailServerThatDoesNotAnswerIsAskedAgainLater(): void
    {
        $mk = new FakeMailboxData();
        $source = new MailServerMicrosoft365Source($mk, new FrozenClock(new \DateTimeImmutable('2026-12-12 12:00:00 UTC')));
        $mk->answer(MailServerMicrosoft365Source::POLL, 502, ['code' => 'source_unavailable']);
        try {
            $source->pollSignIn(self::HANDLE, null);
            self::fail('no exception');
        } catch (MailImportRefused) {
            self::fail('a refusal: the import would fail');
        } catch (\RuntimeException $e) {
            self::assertStringNotContainsString(self::HANDLE, $e->getMessage());
        }
        $mk->fail = true;
        $this->expectException(\RuntimeException::class);
        $source->pollSignIn(self::HANDLE, null);
    }

    /** @param \Closure(): mixed $call */
    private function refusal(\Closure $call): ?string
    {
        try {
            $call();
        } catch (MailImportRefused $e) {
            self::assertStringNotContainsString(self::HANDLE, $e->getMessage());
            self::assertStringNotContainsString(self::REFRESH, $e->getMessage());
            return $e->reason;
        }
        return null;
    }
}
