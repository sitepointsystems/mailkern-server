<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\MailServer\MailDomainService;
use PHPUnit\Framework\TestCase;

/** The summary of a mail domain's records (M5.1): complete, incomplete or unchecked. */
final class MailDomainDnsStatusTest extends TestCase
{
    /** @return array<string, mixed> */
    private static function record(string $purpose, string $status, bool $required = true): array
    {
        return ['purpose' => $purpose, 'status' => $status, 'required' => $required];
    }

    public function testEveryRequiredRecordFoundIsCompleteAndAnyOtherIsIncomplete(): void
    {
        $found = [self::record('spf', 'found'), self::record('dmarc', 'found')];
        self::assertSame('complete', MailDomainService::dnsStatus($found));
        foreach (['missing', 'mismatch', 'pending'] as $status) {
            self::assertSame('incomplete', MailDomainService::dnsStatus([self::record('spf', 'found'), self::record('dmarc', $status)]), $status);
            self::assertSame('incomplete', MailDomainService::dnsStatus([self::record('spf', $status), self::record('dmarc', 'found')]), $status);
        }
        self::assertSame('incomplete', MailDomainService::dnsStatus([self::record('mx', 'missing'), ...$found]), 'MX counts when the platform shows it.');
    }

    public function testAnOptionalRecordDoesNotCountAndNothingKnownIsUnchecked(): void
    {
        $found = [self::record('spf', 'found'), self::record('dmarc', 'found')];
        foreach (['missing', 'mismatch', 'pending'] as $status) {
            self::assertSame('complete', MailDomainService::dnsStatus([...$found, self::record('srv_imaps', $status, false)]), $status);
        }
        $pending = [self::record('spf', 'pending'), self::record('dmarc', 'pending')];
        self::assertSame('unchecked', MailDomainService::dnsStatus($pending));
        self::assertSame('unchecked', MailDomainService::dnsStatus([...$pending, self::record('srv_imaps', 'found', false)]));
        self::assertSame('unchecked', MailDomainService::dnsStatus([]));
    }
}
