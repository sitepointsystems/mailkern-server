<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\MailServer\Linked\LinkedAccount;
use Mailkern\MailServer\Linked\LinkedAccountCheckResult;
use Mailkern\MailServer\Linked\MailServerLinkedAccountCheck;
use Mailkern\MailServer\MailboxData;
use Mailkern\Tests\Support\FakeMailboxData;
use PHPUnit\Framework\TestCase;

/**
 * The connection test of a linked account through mk-mail (#1031): mk-mail's answer becomes each server's outcome, or
 * "cannot be asked now"; the password goes to mk-mail and into no exception.
 */
final class MailServerLinkedAccountCheckTest extends TestCase
{
    private const string PASSWORD = 'linked-app-password-never-shown';
    private const array IMAP = ['host' => 'imap.example.com', 'port' => 993];
    private const array SMTP = ['host' => 'smtp.example.com', 'port' => 587, 'security' => 'starttls'];

    public function testTheAnswers(): void
    {
        $mk = new FakeMailboxData();
        $check = new MailServerLinkedAccountCheck($mk);
        self::assertContains(MailServerLinkedAccountCheck::CHECK, MailboxData::CALLS);

        $mk->answer(MailServerLinkedAccountCheck::CHECK, 200, ['imap' => ['state' => 'ok', 'reason' => null], 'smtp' => ['state' => 'ok', 'reason' => null]]);
        $result = $check->check(self::IMAP, self::SMTP, 'person@example.com', self::PASSWORD);
        self::assertTrue($result->ok());
        self::assertSame([MailServerLinkedAccountCheck::CHECK, [
            'imap' => ['host' => 'imap.example.com', 'port' => 993, 'username' => 'person@example.com', 'password' => self::PASSWORD],
            'smtp' => ['host' => 'smtp.example.com', 'port' => 587, 'security' => 'starttls', 'username' => 'person@example.com', 'password' => self::PASSWORD],
        ]], $mk->calls[0]);

        // #1036: an account that signs in with Google sends its access token for XOAUTH2, never as a password
        $mk->answer(MailServerLinkedAccountCheck::CHECK, 200, ['imap' => ['state' => 'ok', 'reason' => null], 'smtp' => ['state' => 'ok', 'reason' => null]]);
        $check->check(self::IMAP, self::SMTP, 'person@example.com', 'ya29.an-access-token', LinkedAccount::AUTH_OAUTH);
        self::assertSame([
            'imap' => ['host' => 'imap.example.com', 'port' => 993, 'username' => 'person@example.com', 'access_token' => 'ya29.an-access-token'],
            'smtp' => ['host' => 'smtp.example.com', 'port' => 587, 'security' => 'starttls', 'username' => 'person@example.com', 'access_token' => 'ya29.an-access-token'],
        ], $mk->calls[1][1]);

        foreach ([
            [['state' => 'refused', 'reason' => 'certificate_refused'], ['state' => 'unreachable', 'reason' => null], ['certificate_refused', 'unreachable']],
            [['state' => 'refused', 'reason' => 'something_new'], ['state' => 'refused', 'reason' => 'tls_unavailable'], ['sign_in_refused', 'tls_unavailable']],
            [['state' => 'ok'], ['state' => 'refused', 'reason' => 'address_refused'], ['ok', 'address_refused']],
        ] as [$imap, $smtp, $want]) {
            $mk->answer(MailServerLinkedAccountCheck::CHECK, 200, ['imap' => $imap, 'smtp' => $smtp]);
            $result = $check->check(self::IMAP, self::SMTP, 'person', self::PASSWORD);
            self::assertSame($want, [$result->imap, $result->smtp]);
            self::assertFalse($result->ok());
        }
        $mk->answer(MailServerLinkedAccountCheck::CHECK, 422, ['code' => 'invalid']);
        $result = $check->check(self::IMAP, self::SMTP, 'person', self::PASSWORD);
        self::assertSame(['sign_in_refused', 'sign_in_refused'], [$result->imap, $result->smtp]);

        foreach ([[502, ['code' => 'bad_gateway']], [404, ['code' => 'not_found']], [200, ['imap' => ['state' => 'maybe'], 'smtp' => ['state' => 'ok']]], [200, ['imap' => 'ok']]] as [$status, $body]) {
            $mk->answer(MailServerLinkedAccountCheck::CHECK, $status, $body);
            $this->assertCannotBeAsked(fn () => $check->check(self::IMAP, self::SMTP, 'person', self::PASSWORD));
        }
        $mk->fail = true;
        $this->assertCannotBeAsked(fn () => $check->check(self::IMAP, self::SMTP, 'person', self::PASSWORD));
    }

    public function testTheResultAsTheApiShowsIt(): void
    {
        $api = (new LinkedAccountCheckResult('ok', 'tls_unavailable'))->toApi();
        self::assertFalse($api['ok']);
        self::assertSame(['ok', null], [$api['imap']['state'], $api['imap']['reason']]);
        self::assertSame(['refused', 'tls_unavailable'], [$api['smtp']['state'], $api['smtp']['reason']]);
        self::assertStringContainsString('SMTP server', $api['smtp']['message']);
        $this->expectException(\InvalidArgumentException::class);
        new LinkedAccountCheckResult('ok', 'maybe');
    }

    private function assertCannotBeAsked(\Closure $call): void
    {
        try {
            $call();
            self::fail('answered');
        } catch (\RuntimeException $e) {
            self::assertStringNotContainsString(self::PASSWORD, $e->getMessage());
        }
    }
}
