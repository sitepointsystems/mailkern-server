<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Api\ApiResult;
use Mailkern\Kernel\Failure;
use Mailkern\MailServer\OutboundProbes;
use Mailkern\Shared\RateLimit\RateLimiter;
use PHPUnit\Framework\TestCase;

/**
 * The policy of the calls that dial a server an owner typed (#1054), without Redis: the ports that need nothing, the
 * preset servers that are not counted, the one answer on another port, and a limit that cannot be read refusing.
 */
final class OutboundProbesTest extends TestCase
{
    public function testTheUsualPorts(): void
    {
        foreach ([['imap', 993, true], ['imap', 143, false], ['imap', 465, false], ['smtp', 465, true], ['smtp', 587, true], ['smtp', 25, false], ['smtp', 993, false], ['pop3', 995, false]] as [$protocol, $port, $usual]) {
            self::assertSame($usual, OutboundProbes::usualPort($protocol, $port), "$protocol $port");
        }
    }

    public function testOnlyAPresetsOwnServersAreFixed(): void
    {
        self::assertTrue(OutboundProbes::fixed('imap', 'imap.gmail.com', 993));
        self::assertTrue(OutboundProbes::fixed('imap', 'IMAP.Gmail.com', 993));
        self::assertTrue(OutboundProbes::fixed('smtp', 'smtp.mail.me.com', 587));
        self::assertFalse(OutboundProbes::fixed('imap', 'imap.gmail.com', 1993), 'a preset host on another port is typed');
        self::assertFalse(OutboundProbes::fixed('smtp', 'imap.gmail.com', 993), 'the IMAP host as an SMTP server is typed');
        self::assertFalse(OutboundProbes::fixed('imap', 'imap.example.com', 993));
    }

    public function testAnotherPortsFailuresAreOne(): void
    {
        foreach (['sign_in_refused', 'certificate_refused', 'tls_unavailable', 'unreachable', 'source_unreachable'] as $outcome) {
            self::assertSame($outcome, OutboundProbes::told('imap', 993, $outcome), "993 $outcome");
            self::assertSame($outcome, OutboundProbes::told('smtp', 587, $outcome), "587 $outcome");
            self::assertSame('check_failed', OutboundProbes::told('imap', 1993, $outcome), "1993 $outcome");
            self::assertSame('check_failed', OutboundProbes::told('smtp', 2525, $outcome), "2525 $outcome");
        }
        self::assertSame('ok', OutboundProbes::told('smtp', 2525, 'ok'));
        self::assertSame('address_refused', OutboundProbes::told('imap', 8993, 'address_refused'), 'decided before anything is dialled');
    }

    public function testALimitThatCannotBeReadRefuses(): void
    {
        $probes = new OutboundProbes(new RateLimiter(static fn (): \Redis => throw new \RedisException('Redis is down')));
        try {
            $probes->admit(1, [['protocol' => 'imap', 'host' => 'imap.example.com', 'port' => 993]]);
            self::fail('let through');
        } catch (Failure $f) {
            self::assertSame([503, 'probe_limit_unavailable'], [$f->status, $f->errorCode]);
        }
        // a preset's servers never ask the limit
        $probes->admit(1, [['protocol' => 'imap', 'host' => 'imap.gmail.com', 'port' => 993], ['protocol' => 'smtp', 'host' => 'smtp.gmail.com', 'port' => 465]]);
        $this->addToAssertionCount(1);
    }

    public function testA429CarriesRetryAfter(): void
    {
        $result = ApiResult::fromFailure(Failure::tooManyRequests('Wait.', 125, 'probe_limit'));
        self::assertSame([429, 'probe_limit', 125, ['Retry-After' => '125']], [$result->status, $result->body['code'] ?? null, $result->body['retry_after'] ?? null, $result->headers]);
        self::assertSame('125', $result->toResponse()->headers['Retry-After'] ?? null);
        $plain = ApiResult::fromFailure(Failure::tooManyRequests('Wait.'));
        self::assertSame([429, 'too_many_requests', [], false], [$plain->status, $plain->body['code'] ?? null, $plain->headers, isset($plain->body['retry_after'])]);
    }
}
