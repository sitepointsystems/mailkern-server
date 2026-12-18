<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Db\Connection;
use Mailkern\Kernel\SystemClock;
use Mailkern\MailServer\MailDomain;
use Mailkern\MailServer\MailDomainRecords;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

/**
 * The MX, SPF and DMARC records of a mail domain (M2.7, work item #433): how what DNS showed is judged, and how the
 * tenant's own SPF record gets SES added without a second SPF record.
 */
final class MailDomainRecordsTest extends TestCase
{
    /** @return iterable<string, array{0: list<string>, 1: string, 2: string, 3: ?string}> */
    public static function spfCases(): iterable
    {
        yield 'none' => [[], 'missing', MailDomainRecords::DEFAULT_SPF, null];
        yield 'only other TXT' => [['google-site-verification=abc'], 'missing', MailDomainRecords::DEFAULT_SPF, null];
        yield 'ours' => [['v=spf1 include:amazonses.com -all'], 'found', 'v=spf1 include:amazonses.com -all', null];
        yield 'theirs with SES' => [['v=spf1 mx include:amazonses.com ~all', 'other=1'], 'found', 'v=spf1 mx include:amazonses.com ~all', null];
        yield 'theirs without SES' => [['v=spf1 mx ip4:192.0.2.0/24 ~all'], 'mismatch', 'v=spf1 include:amazonses.com mx ip4:192.0.2.0/24 ~all', 'the value here is yours'];
        yield 'upper case' => [['V=SPF1 Include:AmazonSES.com -ALL'], 'found', 'V=SPF1 Include:AmazonSES.com -ALL', null];
        yield 'two records' => [['v=spf1 mx -all', 'v=spf1 a -all'], 'mismatch', 'v=spf1 include:amazonses.com mx -all', '2 SPF records'];
        yield 'a look-alike is not SES' => [['v=spf1 include:amazonses.com.example.net -all'], 'mismatch', 'v=spf1 include:amazonses.com include:amazonses.com.example.net -all', 'the value here is yours'];
        yield 'not spf1' => [['v=spf10 -all'], 'missing', MailDomainRecords::DEFAULT_SPF, null];
        $ten = 'v=spf1 ' . implode(' ', array_map(static fn (int $i): string => "include:_spf$i.example.net", range(1, 10))) . ' -all';
        yield 'too many lookups' => [[$ten], 'mismatch', 'v=spf1 include:amazonses.com ' . substr($ten, 7), 'needs 11 DNS lookups'];
        yield 'control characters' => [["v=spf1 mx\x00\x1b[31m -all"], 'mismatch', 'v=spf1 include:amazonses.com mx [31m -all', 'the value here is yours'];
    }

    /** @param list<string> $seen */
    #[DataProvider('spfCases')]
    public function testSpf(array $seen, string $status, string $value, ?string $note): void
    {
        $judged = MailDomainRecords::judgeSpf($seen);
        self::assertSame([$status, $value], [$judged['status'], $judged['value']]);
        if ($note === null) {
            self::assertNull($judged['note']);
        } else {
            self::assertStringContainsString($note, (string) $judged['note']);
        }
        self::assertDoesNotMatchRegularExpression('/[\x00-\x1F\x7F]/', (string) $judged['seen'] . $judged['value']);
    }

    public function testATooLongSpfRecordIsNotMerged(): void
    {
        $long = 'v=spf1 ' . str_repeat('ip4:192.0.2.1 ', 80) . '-all';
        $judged = MailDomainRecords::judgeSpf([$long]);
        self::assertSame(['mismatch', MailDomainRecords::DEFAULT_SPF], [$judged['status'], $judged['value']]);
        self::assertStringContainsString('too long', (string) $judged['note']);
        self::assertLessThanOrEqual(MailDomainRecords::MAX_SHOWN, mb_strlen((string) $judged['seen']));
    }

    public function testSpfLookups(): void
    {
        self::assertSame(0, MailDomainRecords::spfLookups('v=spf1 ip4:192.0.2.1 ip6:2001:db8::1 -all'));
        self::assertSame(6, MailDomainRecords::spfLookups('v=spf1 a mx a:mail.example.net mx/24 ~include:x.example exists:%{i}.example ip4:192.0.2.1 -all'));
        self::assertSame(2, MailDomainRecords::spfLookups('v=spf1 ptr redirect=_spf.example.net'));
        self::assertSame(0, MailDomainRecords::spfLookups('v=spf1 all'), '"all" is not "a"');
    }

    public function testMx(): void
    {
        self::assertSame(['missing', null], array_slice(array_values(MailDomainRecords::judgeMx('mx.mailkern.example', [])), 0, 2));
        $found = MailDomainRecords::judgeMx('mx.mailkern.example', ['10 MX.mailkern.example.']);
        self::assertSame(['found', '10 MX.mailkern.example.', null], [$found['status'], $found['seen'], $found['note']]);
        $shared = MailDomainRecords::judgeMx('mx.mailkern.example', ['10 mx.mailkern.example', '20 backup.example.net']);
        self::assertSame('found', $shared['status']);
        self::assertStringContainsString('Other MX hosts', (string) $shared['note']);
        $elsewhere = MailDomainRecords::judgeMx('mx.mailkern.example', ['10 mx.mailkern.example.net']);
        self::assertSame('mismatch', $elsewhere['status'], 'a longer name is another host');
    }

    public function testDmarc(): void
    {
        self::assertSame('missing', MailDomainRecords::judgeDmarc([])['status']);
        self::assertSame('mismatch', MailDomainRecords::judgeDmarc(['some text'])['status']);
        $none = MailDomainRecords::judgeDmarc([MailDomainRecords::defaultDmarc('example.com')]);
        self::assertSame('found', $none['status']);
        self::assertStringContainsString('quarantine', (string) $none['note']);
        self::assertSame(['found', null], array_values(array_intersect_key(MailDomainRecords::judgeDmarc(['v=DMARC1;p=reject;rua=mailto:d@example.com']), ['status' => 1, 'note' => 1])));
        self::assertSame('mismatch', MailDomainRecords::judgeDmarc(['v=DMARC1; rua=mailto:d@example.com'])['status'], 'no policy');
        self::assertSame('mismatch', MailDomainRecords::judgeDmarc(['v=DMARC1; p=maybe'])['status']);
        $two = MailDomainRecords::judgeDmarc(['v=DMARC1; p=none', 'v=DMARC1; p=reject']);
        self::assertSame('mismatch', $two['status']);
        self::assertStringContainsString('2 DMARC records', (string) $two['note']);
        self::assertSame('found', MailDomainRecords::judgeDmarc(['v=DMARC1; p=quarantine', 'unrelated'])['status']);
    }

    public function testMergeKeepsWhatItHas(): void
    {
        self::assertSame('v=spf1 include:amazonses.com -all', MailDomainRecords::mergeSpf('v=spf1 -all'));
        self::assertSame('v=spf1   +include:amazonses.com -all', MailDomainRecords::mergeSpf('  v=spf1   +include:amazonses.com -all '), 'already there: unchanged');
        self::assertSame('v=spf1 include:amazonses.com', MailDomainRecords::mergeSpf('v=spf1'));
    }

    /** @return iterable<string, array{0: list<string>, 1: string, 2: ?string}> */
    public static function srvCases(): iterable
    {
        yield 'none' => [[], 'missing', null];
        yield 'ours' => [['0 1 993 mail.mailkern.example'], 'found', null];
        yield 'ours, their priority and weight, upper case' => [['20 50 993 MAIL.Mailkern.Example.'], 'found', null];
        yield 'ours and another' => [['0 1 993 mail.mailkern.example', '10 1 993 imap.example.net'], 'found', 'Other targets'];
        yield 'not offered' => [['0 0 0 .'], 'mismatch', 'not offered'];
        yield 'another port' => [['0 1 143 mail.mailkern.example'], 'mismatch', 'another port'];
        yield 'elsewhere' => [['0 1 993 imap.example.net'], 'mismatch', 'points elsewhere'];
        yield 'a look-alike host' => [['0 1 993 mail.mailkern.example.net'], 'mismatch', 'points elsewhere'];
        yield 'not srv' => [['993 mail.mailkern.example'], 'mismatch', 'not SRV records'];
        yield 'control characters' => [["0 1 993 mail.mailkern.example\x00\x1b"], 'found', null];
    }

    /** @param list<string> $seen */
    #[DataProvider('srvCases')]
    public function testSrv(array $seen, string $status, ?string $note): void
    {
        $judged = MailDomainRecords::judgeSrv('mail.mailkern.example', 993, $seen);
        self::assertSame($status, $judged['status']);
        if ($note === null) {
            self::assertNull($judged['note']);
        } else {
            self::assertStringContainsString($note, (string) $judged['note']);
        }
        self::assertDoesNotMatchRegularExpression('/[\x00-\x1F\x7F]/', (string) $judged['seen']);
    }

    /** @return iterable<string, array{0: list<string>, 1: string, 2: ?string}> */
    public static function davPathCases(): iterable
    {
        yield 'none' => [[], 'missing', null];
        yield 'ours' => [['path=/dav/'], 'found', null];
        yield 'ours without the slash' => [['path=/dav'], 'found', null];
        yield 'ours, upper-case key and spaces' => [[' PATH=/dav/ '], 'found', null];
        yield 'another path' => [['path=/x/'], 'mismatch', 'not where calendars'];
        yield 'ours and another' => [['path=/dav/', 'path=/x/'], 'mismatch', 'More than one path'];
        yield 'no path at all' => [['v=spf1 -all'], 'mismatch', 'name no path'];
        yield 'control characters' => [["path=/dav/\x00\x1b"], 'found', null];
    }

    /** @param list<string> $seen */
    #[DataProvider('davPathCases')]
    public function testDavPath(array $seen, string $status, ?string $note): void
    {
        $judged = MailDomainRecords::judgeDavPath($seen);
        self::assertSame($status, $judged['status']);
        if ($note === null) {
            self::assertNull($judged['note']);
        } else {
            self::assertStringContainsString($note, (string) $judged['note']);
        }
        self::assertDoesNotMatchRegularExpression('/[\x00-\x1F\x7F]/', (string) $judged['seen']);
    }

    public function testTheDavRecordsAreExpectedOnlyForTheServicesThatAreOn(): void
    {
        $domain = new MailDomain(1, 'dom01', 1, 'example.com', true, 'unchecked', null, 0, 0, 1, '2026-12-09 00:00:00', 'x', '2026-12-09 00:00:00', null, null);
        // The connection is lazy: expected() never reaches the database.
        $db = new Connection('mysql:host=unused', 'unused', 'unused', new SystemClock());

        $both = (new MailDomainRecords($db, 'mx.mailkern.example', 'mail.mailkern.example', [], ['caldav', 'carddav']))->expected($domain);
        self::assertSame(['SRV', '_caldavs._tcp.example.com', '0 1 443 mail.mailkern.example.'], $both['srv_caldavs']);
        self::assertSame(['TXT', '_caldavs._tcp.example.com', 'path=/dav/'], $both['txt_caldavs']);
        self::assertSame(['SRV', '_carddavs._tcp.example.com', '0 1 443 mail.mailkern.example.'], $both['srv_carddavs']);
        self::assertSame(['TXT', '_carddavs._tcp.example.com', 'path=/dav/'], $both['txt_carddavs']);

        $calendars = (new MailDomainRecords($db, 'mx.mailkern.example', 'mail.mailkern.example', [], ['caldav']))->expected($domain);
        self::assertArrayHasKey('srv_caldavs', $calendars);
        self::assertArrayNotHasKey('srv_carddavs', $calendars);
        self::assertArrayNotHasKey('txt_carddavs', $calendars);

        $off = (new MailDomainRecords($db, 'mx.mailkern.example', 'mail.mailkern.example'))->expected($domain);
        self::assertSame([], array_values(array_filter(array_keys($off), static fn (string $p): bool => str_contains($p, 'dav'))));

        $noHost = (new MailDomainRecords($db, 'mx.mailkern.example', null, [], ['caldav', 'carddav']))->expected($domain);
        self::assertSame(['mx', 'spf', 'dmarc'], array_keys($noHost), 'without a clients\' host there is nothing to point at');
        foreach (array_keys($both) as $purpose) {
            self::assertContains($purpose, MailDomainRecords::PURPOSES);
        }
    }

    /** #708: the POP3 SRV record only where POP3 is served, as autoconfig offers POP3 only then. */
    public function testThePop3RecordIsExpectedOnlyWherePop3IsServed(): void
    {
        $domain = new MailDomain(1, 'dom01', 1, 'example.com', true, 'unchecked', null, 0, 0, 1, '2026-12-09 00:00:00', 'x', '2026-12-09 00:00:00', null, null);
        $db = new Connection('mysql:host=unused', 'unused', 'unused', new SystemClock());
        $served = (new MailDomainRecords($db, 'mx.mailkern.example', 'mail.mailkern.example', ['srv_pop3s' => 1995]))->expected($domain);
        self::assertSame(['SRV', '_pop3s._tcp.example.com', '0 1 1995 mail.mailkern.example.'], $served['srv_pop3s']);
        $off = (new MailDomainRecords($db, 'mx.mailkern.example', 'mail.mailkern.example', [], [], false))->expected($domain);
        self::assertArrayNotHasKey('srv_pop3s', $off);
        self::assertArrayHasKey('srv_imaps', $off);
    }

    public function testSrvTakesAnyOutsideTextWithinItsLimits(): void
    {
        // What DNS showed is outside text: random bytes never break the judgement or what is kept.
        mt_srand(450);
        for ($i = 0; $i < 500; $i++) {
            $seen = [];
            for ($j = mt_rand(0, 4); $j > 0; $j--) {
                $seen[] = mt_rand(0, 1) === 1 ? random_bytes(mt_rand(1, 400)) : mt_rand(0, 99) . ' ' . mt_rand(0, 99) . ' ' . mt_rand(0, 99999) . ' ' . bin2hex(random_bytes(mt_rand(1, 150)));
            }
            $judged = MailDomainRecords::judgeSrv('mail.mailkern.example', 465, $seen);
            self::assertContains($judged['status'], ['missing', 'mismatch'], 'random targets are never ours');
            self::assertLessThanOrEqual(MailDomainRecords::MAX_SHOWN, mb_strlen((string) $judged['seen']));
            self::assertTrue(mb_check_encoding((string) $judged['seen'], 'UTF-8'));
            self::assertDoesNotMatchRegularExpression('/[\x00-\x1F\x7F]/', (string) $judged['seen']);
        }
    }
}
