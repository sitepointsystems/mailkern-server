<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Domains\DnsRecords;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

/**
 * The records a sending domain needs (HeySender's ConnectionService::dnsRecords, kept record for record) and
 * how what DNS answered is judged against them.
 */
final class DnsRecordsTest extends TestCase
{
    /** HeySender's test of the same name, against Mailkern's generator. */
    public function testDnsRecordsForDkim(): void
    {
        $records = DnsRecords::expected('example.com', ['tok1', 'tok2', 'tok3'], null, 'eu-west-1');
        self::assertCount(4, $records);
        self::assertSame(['purpose' => 'dkim', 'type' => 'CNAME', 'name' => 'tok1._domainkey.example.com', 'value' => 'tok1.dkim.amazonses.com', 'required' => true], $records[0]);
        self::assertSame('TXT', $records[3]['type']);
        self::assertSame(['dmarc', '_dmarc.example.com', 'v=DMARC1; p=none; rua=mailto:dmarc@example.com', false], [$records[3]['purpose'], $records[3]['name'], $records[3]['value'], $records[3]['required']]);
    }

    public function testACustomMailFromAddsItsMxInTheRegionAndItsSpf(): void
    {
        $records = DnsRecords::expected('example.com', ['tok1', 'tok2', 'tok3'], 'mail.example.com', 'us-west-2');
        self::assertSame(['dkim', 'dkim', 'dkim', 'mail_from_mx', 'mail_from_spf', 'dmarc'], array_column($records, 'purpose'));
        self::assertSame(['MX', 'mail.example.com', '10 feedback-smtp.us-west-2.amazonses.com', false], [$records[3]['type'], $records[3]['name'], $records[3]['value'], $records[3]['required']]);
        self::assertSame(['TXT', 'mail.example.com', 'v=spf1 include:amazonses.com ~all', false], [$records[4]['type'], $records[4]['name'], $records[4]['value'], $records[4]['required']]);
        self::assertSame(['dkim'], array_values(array_unique(array_column(array_filter($records, static fn (array $r): bool => $r['required']), 'purpose'))), 'Only DKIM is required.');
    }

    public function testBeforeSesHandsOutTokensOnlyTheRecordsThatDoNotNeedThemAreThere(): void
    {
        self::assertSame(['mail_from_mx', 'mail_from_spf', 'dmarc'], array_column(DnsRecords::expected('example.com', [], 'mail.example.com', 'eu-west-1'), 'purpose'));
        self::assertNotContains('spf_root', array_column(DnsRecords::expected('example.com', ['t'], 'mail.example.com', 'eu-west-1'), 'purpose'), 'No SPF on the root domain: MAIL FROM carries SPF alignment.');
    }

    /** @return iterable<string, array{string, string, list<string>, string}> */
    public static function judgements(): iterable
    {
        $cname = 'tok1.dkim.amazonses.com';
        yield 'dkim found' => ['dkim', $cname, [$cname], 'found'];
        yield 'dkim found, case and dot differ' => ['dkim', $cname, ['TOK1.DKIM.AMAZONSES.COM.'], 'found'];
        yield 'dkim missing' => ['dkim', $cname, [], 'missing'];
        yield 'dkim pointing elsewhere' => ['dkim', $cname, ['tok1.dkim.example.net'], 'mismatch'];
        $mx = '10 feedback-smtp.eu-west-1.amazonses.com';
        yield 'mx found' => ['mail_from_mx', $mx, [$mx], 'found'];
        yield 'mx found with another priority' => ['mail_from_mx', $mx, ['20 feedback-smtp.eu-west-1.amazonses.com'], 'found'];
        yield 'mx in another region' => ['mail_from_mx', $mx, ['10 feedback-smtp.us-east-1.amazonses.com'], 'mismatch'];
        yield 'mx missing' => ['mail_from_mx', $mx, [], 'missing'];
        $spf = 'v=spf1 include:amazonses.com ~all';
        yield 'spf found' => ['mail_from_spf', $spf, [$spf], 'found'];
        yield 'spf with more includes' => ['mail_from_spf', $spf, ['v=spf1 include:_spf.example.net include:amazonses.com -all'], 'found'];
        yield 'spf without amazonses' => ['mail_from_spf', $spf, ['v=spf1 include:_spf.example.net ~all'], 'mismatch'];
        yield 'two spf records are invalid' => ['mail_from_spf', $spf, [$spf, 'v=spf1 -all'], 'mismatch'];
        yield 'other txt only' => ['mail_from_spf', $spf, ['google-site-verification=abc'], 'mismatch'];
        yield 'spf missing' => ['mail_from_spf', $spf, [], 'missing'];
        $dmarc = 'v=DMARC1; p=none; rua=mailto:dmarc@example.com';
        yield 'dmarc as advised' => ['dmarc', $dmarc, [$dmarc], 'found'];
        yield 'dmarc of their own counts' => ['dmarc', $dmarc, ['v=DMARC1; p=reject'], 'found'];
        yield 'dmarc name with another txt' => ['dmarc', $dmarc, ['something else'], 'mismatch'];
        yield 'dmarc missing' => ['dmarc', $dmarc, [], 'missing'];
    }

    /** @param list<string> $seen */
    #[DataProvider('judgements')]
    public function testWhatDnsAnsweredIsJudged(string $purpose, string $expected, array $seen, string $status): void
    {
        $result = DnsRecords::judge($purpose, $expected, $seen);
        self::assertSame($status, $result['status']);
        self::assertSame($seen === [] ? null : $result['seen'], $result['seen']);
        if ($seen !== []) {
            self::assertNotNull($result['seen'], 'What DNS showed is kept, to show a mismatch.');
        }
    }
}
