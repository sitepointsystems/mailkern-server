<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Domains\DomainState;
use PHPUnit\Framework\TestCase;

/** The state machine of a sending domain: verified only when SES and DNS agree, and a sentence for each state. */
final class DomainStateTest extends TestCase
{
    /** @return array{state: string, reason: string} */
    private function derive(bool $usable = true, bool $created = true, ?string $error = null, ?string $dkim = 'pending', int $records = 3, int $found = 0, bool $wasVerified = false): array
    {
        return DomainState::derive($usable, $created, $error, $dkim, $records, $found, $wasVerified);
    }

    public function testPendingUntilTheIdentityExists(): void
    {
        self::assertSame('pending', $this->derive(usable: false, created: false, dkim: null, records: 0)['state']);
        self::assertStringContainsString('no working key', $this->derive(usable: false, created: false, dkim: null, records: 0)['reason']);
        self::assertStringContainsString('Check now', $this->derive(created: false, dkim: null, records: 0)['reason']);
        self::assertSame(['pending', 'SES could not create the identity: AccessDenied.'], array_values($this->derive(created: false, error: 'SES could not create the identity: AccessDenied.', dkim: null, records: 0)));
    }

    public function testVerifiedNeedsSesAndDnsBoth(): void
    {
        self::assertSame('verifying', $this->derive(dkim: 'pending', found: 3)['state'], 'DNS alone is not enough.');
        self::assertStringContainsString('SES confirms them', $this->derive(dkim: 'pending', found: 3)['reason']);
        self::assertSame('verifying', $this->derive(dkim: 'success', found: 2)['state'], 'SES alone is not enough.');
        self::assertStringContainsString('1 DKIM record is not found', $this->derive(dkim: 'success', found: 2)['reason']);
        self::assertStringContainsString('3 DKIM records are not found', $this->derive(found: 0)['reason']);
        self::assertSame('verified', $this->derive(dkim: 'success', found: 3)['state']);
        self::assertSame('verifying', $this->derive(dkim: 'pending', records: 0)['state'], 'No tokens yet.');
    }

    public function testFailingOnceVerifiedOrWhenSesGaveUp(): void
    {
        self::assertSame('failing', $this->derive(dkim: 'success', found: 2, wasVerified: true)['state']);
        self::assertStringContainsString('no longer found in DNS', $this->derive(dkim: 'success', found: 2, wasVerified: true)['reason']);
        self::assertStringContainsString('SES no longer reports', $this->derive(dkim: 'temporary_failure', found: 3, wasVerified: true)['reason']);
        self::assertSame('failing', $this->derive(dkim: 'failed', found: 3)['state'], 'SES stopped looking after 72 hours.');
        self::assertSame('verified', $this->derive(dkim: 'success', found: 3, wasVerified: true)['state'], 'Back once both agree again.');
    }

    public function testEveryStateHasALabelAndAShortReason(): void
    {
        self::assertSame(DomainState::ALL, array_keys(DomainState::LABELS));
        self::assertLessThanOrEqual(500, mb_strlen($this->derive(created: false, error: str_repeat('x', 900), dkim: null)['reason']));
    }
}
