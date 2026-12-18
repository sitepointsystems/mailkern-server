<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\MailServer\MailDomainService;
use PHPUnit\Framework\TestCase;

/** The summary of a mail domain's records (M5.1): complete, incomplete or unchecked. */
final class MailDomainDnsStatusTest extends TestCase
{
    /** @return array<string, mixed> */
    private static function dkim(string $status, ?string $retireAfter = null): array
    {
        return ['purpose' => 'dkim', 'status' => $status, 'retire_after' => $retireAfter];
    }

    /** @return array<string, mixed> */
    private static function record(string $purpose, string $status): array
    {
        return ['purpose' => $purpose, 'status' => $status];
    }

    public function testEveryRecordFoundIsCompleteAndAnyOtherIsIncomplete(): void
    {
        $found = [self::record('spf', 'found'), self::record('dmarc', 'found')];
        self::assertSame('complete', MailDomainService::dnsStatus([self::dkim('found'), self::dkim('found')], $found));
        foreach (['missing', 'mismatch', 'pending'] as $status) {
            self::assertSame('incomplete', MailDomainService::dnsStatus([self::dkim('found'), self::dkim($status)], $found), $status);
            self::assertSame('incomplete', MailDomainService::dnsStatus([self::dkim('found')], [self::record('spf', 'found'), self::record('dmarc', $status)]), $status);
        }
        self::assertSame('incomplete', MailDomainService::dnsStatus([self::dkim('found')], [self::record('mx', 'missing'), ...$found]), 'MX counts when the platform shows it.');
    }

    public function testARetiringKeyDoesNotCountAndNothingKnownIsUnchecked(): void
    {
        $found = [self::record('spf', 'found'), self::record('dmarc', 'found')];
        self::assertSame('complete', MailDomainService::dnsStatus([self::dkim('found'), self::dkim('missing', '2026-12-10T00:00:00.000Z')], $found));
        self::assertSame('incomplete', MailDomainService::dnsStatus([self::dkim('missing'), self::dkim('found', '2026-12-10T00:00:00.000Z')], $found), 'The new key must be found, not only the old one.');
        self::assertSame('unchecked', MailDomainService::dnsStatus([self::dkim('pending')], [self::record('spf', 'pending'), self::record('dmarc', 'pending')]));
        self::assertSame('unchecked', MailDomainService::dnsStatus([], []));
    }
}
