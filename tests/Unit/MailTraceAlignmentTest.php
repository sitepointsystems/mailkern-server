<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Ui\MailTracePages;
use PHPUnit\Framework\TestCase;

/**
 * The DMARC line of a mail trace in plain words (work item #709): a From domain without a DMARC policy whose SPF and
 * DKIM passed for it is aligned, and a pass for another domain is named, so "not aligned" says why.
 */
final class MailTraceAlignmentTest extends TestCase
{
    /** @return array<string, mixed> */
    private static function dmarc(string $result, bool $spf = false, bool $dkim = false, string $from = 'example.com'): array
    {
        return ['result' => $result, 'from_domain' => $from, 'policy' => '', 'disposition' => '', 'spf_aligned' => $spf, 'dkim_aligned' => $dkim, 'reason' => $result === 'none' ? 'no DMARC policy' : ''];
    }

    /** @return array<string, string> */
    private static function spf(string $domain, string $result = 'pass'): array
    {
        return ['result' => $result, 'domain' => $domain, 'identity' => 'mailfrom', 'mechanism' => 'include'];
    }

    /** @return array<string, string> */
    private static function sig(string $domain, string $result = 'pass'): array
    {
        return ['domain' => $domain, 'selector' => 's1', 'algorithm' => 'rsa-sha256', 'result' => $result, 'reason' => ''];
    }

    public function testNoPolicyButBothPassForTheFromDomainIsAlignedWithoutNotes(): void
    {
        // what an older mail server wrote: result none, both flags false
        $d = MailTracePages::alignment(self::dmarc('none'), self::spf('example.com'), [self::sig('example.com')]);
        self::assertTrue($d['spf_aligned']);
        self::assertTrue($d['dkim_aligned']);
        self::assertSame([], $d['notes']);

        $sub = MailTracePages::alignment(self::dmarc('none'), self::spf('bounce.example.com'), [self::sig('mail.example.com')]);
        self::assertTrue($sub['spf_aligned'] && $sub['dkim_aligned'], 'relaxed: a domain under the From domain aligns');
    }

    public function testAProvidersBounceDomainIsNamed(): void
    {
        $d = MailTracePages::alignment(self::dmarc('none'), self::spf('bounces.provider.example'), [self::sig('provider.example'), self::sig('example.com')]);
        self::assertFalse($d['spf_aligned']);
        self::assertTrue($d['dkim_aligned']);
        self::assertSame(["SPF passes for bounces.provider.example, not for the From domain example.com: mail goes out with that domain as its envelope sender (often the sending provider's bounce domain). A custom MAIL FROM domain under example.com would align it."], $d['notes']);
    }

    public function testFailuresAreSaidPlainly(): void
    {
        $d = MailTracePages::alignment(self::dmarc('fail'), self::spf('example.com', 'softfail'), [self::sig('example.com', 'fail'), self::sig('lookalike-example.com')]);
        self::assertSame([
            'SPF did not pass for the envelope sender, so it cannot align with example.com.',
            'DKIM passes for lookalike-example.com, not for the From domain example.com: no signature of example.com (or a domain under it) passed.',
        ], $d['notes']);
        self::assertSame(['No DKIM signature passed for example.com.'], MailTracePages::alignment(self::dmarc('fail', spf: true), self::spf('example.com'), [])['notes']);
    }

    public function testAVerdictTheMailServerMadeIsKept(): void
    {
        // with a policy, the mail server's flags stand (strict alignment may refuse what relaxed would take)
        $d = MailTracePages::alignment(self::dmarc('fail'), self::spf('mail.example.com'), [self::sig('mail.example.com')]);
        self::assertFalse($d['spf_aligned']);
        self::assertFalse($d['dkim_aligned']);
        self::assertSame([
            'SPF passes for mail.example.com, but the DMARC policy of example.com asks for strict alignment (aspf=s): only example.com itself counts.',
            'DKIM passes for mail.example.com, but the DMARC policy of example.com asks for strict alignment (adkim=s): only a signature of example.com itself counts.',
        ], $d['notes']);
        $pass = MailTracePages::alignment(self::dmarc('pass', true, true), self::spf('example.com'), [self::sig('example.com')]);
        self::assertSame([true, true, []], [$pass['spf_aligned'], $pass['dkim_aligned'], $pass['notes']]);
    }
}
