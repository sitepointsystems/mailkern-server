<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Kernel\Failure;
use Mailkern\MailServer\OutboundProbes;
use Mailkern\MailServer\OutboundTry;
use Mailkern\Tests\Support\IntegrationTestCase;

/**
 * The counting of the calls that dial a typed server, in the real Redis (#2221): a try is counted before the connection
 * is made and given back when it worked, its own count only; failures stay; and the ceiling counts everything.
 */
final class OutboundProbesTest extends IntegrationTestCase
{
    private const array TYPED = [['protocol' => 'imap', 'host' => 'imap.example.net', 'port' => 993]];

    /** A mailbox's own try, or the code it was refused with. */
    private function try(int $tenant = 1, int $mailbox = 1): OutboundTry|string
    {
        try {
            return $this->services->outboundProbes()->admit($tenant, self::TYPED, $mailbox, true);
        } catch (Failure $f) {
            self::assertSame(429, $f->status);
            return $f->errorCode;
        }
    }

    public function testTheNumbersAreTheOnesDecided(): void
    {
        self::assertSame([10, 20, 100, 60], [OutboundProbes::PER_MAILBOX, OutboundProbes::PER_TENANT, OutboundProbes::PER_INSTALLATION, OutboundProbes::PER_MAILBOX_IN_ALL]);
    }

    public function testTwentyTriesAtTheSameMomentDoNotGetPastTheLimit(): void
    {
        $tries = array_map(fn (): OutboundTry|string => $this->try(), range(1, 20));
        $through = array_filter($tries, static fn (OutboundTry|string $t): bool => $t instanceof OutboundTry);
        self::assertCount(10, $through, 'each is counted before any has its answer');
        // all ten work: the ones refused meanwhile hold nothing, so ten more can be made
        foreach ($through as $try) {
            $try->succeeded();
        }
        $tries = array_map(fn (): OutboundTry|string => $this->try(), range(1, 11));
        self::assertSame('probe_limit', array_pop($tries));
        self::assertNotContains('probe_limit', $tries);
    }

    public function testASuccessGivesBackItsOwnTryOnce(): void
    {
        foreach (range(1, 9) as $_) {
            self::assertInstanceOf(OutboundTry::class, $this->try());
        }
        $worked = $this->try();
        self::assertInstanceOf(OutboundTry::class, $worked);
        $worked->succeeded();
        $worked->succeeded();
        self::assertInstanceOf(OutboundTry::class, $this->try(), 'the tenth, as nine have failed');
        self::assertSame('probe_limit', $this->try());
    }

    public function testTheCeilingCountsWhatWorkedAndSaysHowLongToWait(): void
    {
        foreach (range(1, 60) as $n) {
            $try = $this->try();
            self::assertInstanceOf(OutboundTry::class, $try, "try $n");
            $try->succeeded();
        }
        try {
            $this->services->outboundProbes()->admit(1, self::TYPED, 1, true);
            self::fail('let through');
        } catch (Failure $f) {
            self::assertSame([429, 'probe_limit'], [$f->status, $f->errorCode]);
            self::assertMatchesRegularExpression('/\(60\): try again in (a minute|\d+ minutes)\.$/', $f->getMessage());
        }
        self::assertInstanceOf(OutboundTry::class, $this->try(1, 2), 'the ceiling is the mailbox\'s own');
    }

    public function testOneTenantsFailuresDoNotLockOutAnotherUpToTheInstallationsLimit(): void
    {
        foreach (range(1, 5) as $tenant) {
            foreach (range(1, 20) as $n) {
                self::assertInstanceOf(OutboundTry::class, $this->try($tenant, $tenant * 100 + $n), "tenant $tenant, failure $n");
            }
            self::assertSame('probe_limit', $this->try($tenant, $tenant * 100), "tenant $tenant is over its own limit");
        }
        self::assertSame('probe_limit', $this->try(6, 600), 'a hundred failures in all: the installation\'s limit');
    }

    public function testATryIsGivenBackInTheHourItWasCountedInAndNeverBelowZero(): void
    {
        $limiter = $this->services->rateLimiter();
        $now = 1_800_000_000;
        $limiter->hit('give-back', 5, 3600, $now);
        $limiter->hit('give-back', 5, 3600, $now + 3600);
        $limiter->giveBack('give-back', 3600, $now);
        $limiter->giveBack('give-back', 3600, $now);
        self::assertSame([true, 4], array_slice($limiter->hit('give-back', 5, 3600, $now), 0, 2), 'the count was zero, not less');
        self::assertSame([true, 3], array_slice($limiter->hit('give-back', 5, 3600, $now + 3600), 0, 2), 'the next hour kept its own');
        $limiter->giveBack('never-counted', 3600, $now);
        self::assertSame(0, (int) $this->services->redis()->exists('mk:rl:never-counted:' . intdiv($now, 3600)), 'no key without an end');
    }
}
