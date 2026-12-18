<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\MailServer\DmarcRua;
use PHPUnit\Framework\TestCase;

/** Where a domain wants its DMARC aggregate reports (M5.6): the rua tag, read with limits. */
final class DmarcRuaTest extends TestCase
{
    public function testTheMailtoAddressesWithTheirSizeLimits(): void
    {
        self::assertSame([
            ['address' => 'dmarc@example.com', 'max_bytes' => null],
            ['address' => 'agg@reports.example', 'max_bytes' => 10 * 1048576],
        ], DmarcRua::parse('v=DMARC1; p=reject; rua=mailto:DMARC@Example.com, mailto:agg@reports.example!10m; ruf=mailto:f@example.com'));
        self::assertSame([['address' => 'a@example.com', 'max_bytes' => 500]], DmarcRua::parse('v=DMARC1;p=none;rua=mailto:a@example.com!500'));
        self::assertSame([['address' => 'a+b@example.com', 'max_bytes' => 2048]], DmarcRua::parse('v=DMARC1; rua=mailto:a%2Bb@example.com!2K'));
    }

    public function testWhatIsPassedOver(): void
    {
        // https, an hfield, a bad size, a non-address: passed over; the good one stays
        self::assertSame([['address' => 'ok@example.com', 'max_bytes' => null]], DmarcRua::parse(
            'v=DMARC1; rua=https://example.com/r, mailto:x@example.com?subject=hi, mailto:y@example.com!10x, mailto:not-an-address, mailto:ok@example.com',
        ));
        // at most two, without repeats
        self::assertSame(['a@example.com', 'b@example.com'], array_column(DmarcRua::parse('v=DMARC1; rua=mailto:a@example.com,mailto:A@example.com,mailto:b@example.com,mailto:c@example.com'), 'address'));
        // no rua, not a DMARC record, a broken tag list, a repeated tag, too long
        foreach ([
            'v=DMARC1; p=reject',
            'v=spf1 rua=mailto:a@example.com',
            'p=reject; v=DMARC1; rua=mailto:a@example.com',
            'v=DMARC1; p reject; rua=mailto:a@example.com',
            'v=DMARC1; rua=mailto:a@example.com; rua=mailto:b@example.com',
            'v=DMARC1; rua=mailto:a@example.com; x=' . str_repeat('a', 4100),
            'v=DMARC1; rua=',
        ] as $record) {
            self::assertSame([], DmarcRua::parse($record), $record);
        }
        // a huge size limit does not overflow
        self::assertSame(PHP_INT_MAX, DmarcRua::parse('v=DMARC1; rua=mailto:a@example.com!999999999999t')[0]['max_bytes']);
    }

    public function testTheRecordAmongTheTxtValues(): void
    {
        self::assertSame('v=DMARC1; p=none', DmarcRua::record(['google-site-verification=x', 'v=DMARC1; p=none']));
        self::assertNull(DmarcRua::record(['v=DMARC1; p=none', 'v=DMARC1; p=reject']), 'two records: none');
        self::assertNull(DmarcRua::record([]));
    }

    public function testExternalDestinations(): void
    {
        self::assertTrue(DmarcRua::internal('example.com', 'example.com'));
        self::assertTrue(DmarcRua::internal('news.example.com', 'example.com'));
        self::assertTrue(DmarcRua::internal('example.com', 'reports.example.com'));
        self::assertFalse(DmarcRua::internal('example.com', 'badexample.com'));
        self::assertFalse(DmarcRua::internal('example.com', 'reports.example'));
        self::assertSame('example.com._report._dmarc.reports.example', DmarcRua::verificationName('Example.com.', 'reports.example'));
        self::assertTrue(DmarcRua::accepts(['v=DMARC1']));
        self::assertTrue(DmarcRua::accepts(['other', 'v=DMARC1; rua=mailto:x@y.example']));
        self::assertFalse(DmarcRua::accepts(['v=DMARC2', 'DMARC1']));
    }

    /** Security first: whatever a TXT record says, the parser ends with at most two canonical addresses, never throws. */
    public function testFuzzedRecords(): void
    {
        $pieces = ['v=DMARC1', ';', ' ', 'rua=', 'mailto:', 'a@example.com', '!', '10m', ',', '%40', '%00', '?', '=', "\x00", "\xff", 'é', 'https://', '@', '.', 'k', '99999999999999', '<', '>', '"', 'p=reject'];
        mt_srand(449);
        for ($i = 0; $i < 3000; $i++) {
            $s = '';
            for ($n = mt_rand(1, 24); $n > 0; $n--) {
                $s .= $pieces[mt_rand(0, count($pieces) - 1)];
            }
            $out = DmarcRua::parse($s);
            self::assertLessThanOrEqual(DmarcRua::MAX_URIS, count($out));
            foreach ($out as $d) {
                self::assertMatchesRegularExpression('/^[^\x00-\x20,;<>"\\\\]+@[a-z0-9.-]+$/', $d['address'], $s);
                self::assertTrue($d['max_bytes'] === null || $d['max_bytes'] >= 0);
            }
        }
    }
}
