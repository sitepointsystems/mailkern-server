<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\MailServer\DmarcAggregate;
use PHPUnit\Framework\TestCase;

/** One DMARC aggregate report from trace events (M5.6): counting, what is applied, the XML, and bad values. */
final class DmarcAggregateTest extends TestCase
{
    /** @return array<string, mixed> one result of a dmarc event, as mk-mail writes it */
    private static function dmarcResult(array $over = []): array
    {
        return $over + [
            'result' => 'pass', 'from_domain' => 'bank.example', 'policy_domain' => 'bank.example', 'org_domain' => 'bank.example',
            'policy' => 'quarantine', 'disposition' => 'none', 'spf_aligned' => false, 'dkim_aligned' => true, 'reason' => '',
            'published' => ['p' => 'quarantine', 'sp' => '', 'np' => 'reject', 'adkim' => 'r', 'aspf' => 's', 't' => false],
        ];
    }

    private const array SPF = ['result' => 'pass', 'identity' => 'mailfrom', 'domain' => 'bounces.bank.example'];
    private const array DKIM = ['signatures' => [['domain' => 'bank.example', 'selector' => 's1', 'algorithm' => 'rsa-sha256', 'result' => 'pass', 'reason' => '']]];

    public function testMessagesAreCountedByWhatTheRowSays(): void
    {
        $a = new DmarcAggregate('bank.example');
        self::assertTrue($a->add(self::dmarcResult(), '192.0.2.10', self::SPF, self::DKIM, 'accept', false));
        self::assertTrue($a->add(self::dmarcResult(), '192.0.2.10', self::SPF, self::DKIM, 'accept', false));
        $fail = self::dmarcResult(['result' => 'fail', 'disposition' => 'quarantine', 'dkim_aligned' => false]);
        self::assertTrue($a->add($fail, '2001:db8::1', null, null, 'quarantine', false));
        // a quarantine the tenant's filter did not apply: none, local_policy
        self::assertTrue($a->add($fail, '2001:db8::1', null, null, 'accept', false));
        // a reject the session applied
        self::assertTrue($a->add(self::dmarcResult(['result' => 'fail', 'disposition' => 'reject', 'dkim_aligned' => false]), '198.51.100.7', null, null, null, true));
        self::assertSame(5, $a->messages);
        $rows = $a->records();
        self::assertCount(4, $rows);
        self::assertSame([2, '192.0.2.10', 'none', 'pass', 'fail', 'bounces.bank.example'], [$rows[0]['count'], $rows[0]['row']['source_ip'], $rows[0]['row']['disposition'], $rows[0]['row']['dkim'], $rows[0]['row']['spf'], $rows[0]['row']['envelope_from']]);
        $dispositions = array_map(static fn (array $r): string => $r['row']['disposition'] . '/' . ($r['row']['reason'] ?? '-'), $rows);
        self::assertEqualsCanonicalizing(['none/-', 'quarantine/-', 'none/local_policy', 'reject/-'], $dispositions);
    }

    public function testTheXml(): void
    {
        $a = new DmarcAggregate('bank.example');
        $a->add(self::dmarcResult(), '192.0.2.10', self::SPF, self::DKIM, 'accept', false);
        $a->add(self::dmarcResult(['result' => 'fail', 'disposition' => 'quarantine', 'dkim_aligned' => false]), '192.0.2.11', ['result' => 'pass', 'identity' => 'helo', 'domain' => 'mx.bank.example'], null, 'tag', false);
        $day = new \DateTimeImmutable('2026-12-02 00:00:00', new \DateTimeZone('UTC'));
        $xml = $a->xml('receiver.example', 'dmarc-reports@receiver.example', 'mk20261202.abc', $day, $day->modify('+1 day -1 second'));
        $doc = simplexml_load_string($xml);
        self::assertNotFalse($doc);
        self::assertSame('urn:ietf:params:xml:ns:dmarc-2.0', $doc->getNamespaces()[''] ?? null);
        $doc->registerXPathNamespace('d', 'urn:ietf:params:xml:ns:dmarc-2.0');
        $v = static fn (string $path): string => (string) ($doc->xpath($path)[0] ?? '');
        self::assertSame('receiver.example', $v('//d:report_metadata/d:org_name'));
        self::assertSame('mk20261202.abc', $v('//d:report_metadata/d:report_id'));
        self::assertSame((string) $day->getTimestamp(), $v('//d:date_range/d:begin'));
        self::assertSame((string) ($day->getTimestamp() + 86399), $v('//d:date_range/d:end'));
        self::assertSame(['bank.example', 'r', 's', 'quarantine', 'reject', 'treewalk', 'n'], [$v('//d:policy_published/d:domain'), $v('//d:policy_published/d:adkim'), $v('//d:policy_published/d:aspf'), $v('//d:policy_published/d:p'), $v('//d:policy_published/d:np'), $v('//d:policy_published/d:discovery_method'), $v('//d:policy_published/d:testing')]);
        self::assertSame([], $doc->xpath('//d:policy_published/d:sp'), 'sp absent when the record has none');
        self::assertCount(2, $doc->xpath('//d:record'));
        self::assertSame('s1', $v('//d:record[d:row/d:source_ip="192.0.2.10"]/d:auth_results/d:dkim/d:selector'));
        self::assertSame('bounces.bank.example', $v('//d:record[d:row/d:source_ip="192.0.2.10"]/d:identifiers/d:envelope_from'));
        // the null sender: SPF checked HELO, so no envelope_from and scope helo
        self::assertSame([], $doc->xpath('//d:record[d:row/d:source_ip="192.0.2.11"]/d:identifiers/d:envelope_from'));
        self::assertSame(['helo', 'quarantine'], [$v('//d:record[d:row/d:source_ip="192.0.2.11"]/d:auth_results/d:spf/d:scope'), $v('//d:record[d:row/d:source_ip="192.0.2.11"]/d:row/d:policy_evaluated/d:disposition')]);
        self::assertStringNotContainsString('@bank', $xml, 'no address of a sender');
    }

    public function testBadValuesStayOut(): void
    {
        $a = new DmarcAggregate('bank.example');
        foreach ([
            [self::dmarcResult(), 'not-an-ip'],
            [self::dmarcResult(['from_domain' => '<script>']), '192.0.2.1'],
            [self::dmarcResult(['disposition' => 'drop']), '192.0.2.1'],
            [self::dmarcResult(['published' => ['p' => 'nuke']]), '192.0.2.1'],
            [self::dmarcResult(['published' => 'p=reject']), '192.0.2.1'],
            [self::dmarcResult(['spf_aligned' => 'yes']), '192.0.2.1'],
        ] as [$result, $ip]) {
            self::assertFalse($a->add($result, $ip, null, null, null, false), json_encode($result) ?: '');
        }
        self::assertSame(0, $a->messages);
        // a bad signature or SPF value is dropped, the message still counts
        self::assertTrue($a->add(self::dmarcResult(), '192.0.2.1', ['result' => 'great', 'domain' => 'x.example'], ['signatures' => [['domain' => 'a b', 'selector' => 's', 'result' => 'pass'], 'junk']], null, false));
        $row = $a->records()[0]['row'];
        self::assertSame([[], 'none', ''], [$row['auth_dkim'], $row['auth_spf']['result'], $row['envelope_from']]);
        self::assertNull(DmarcAggregate::reportable(self::dmarcResult(['result' => 'temperror'])));
        self::assertNull(DmarcAggregate::reportable(self::dmarcResult(['published' => null])));
        self::assertSame('bank.example', DmarcAggregate::reportable(self::dmarcResult()));
    }

    public function testRowsAreCapped(): void
    {
        $a = new DmarcAggregate('bank.example');
        for ($i = 0; $i < DmarcAggregate::MAX_RECORDS + 3; $i++) {
            $a->add(self::dmarcResult(), long2ip(0x0A000000 + $i), null, null, null, false);
        }
        self::assertCount(DmarcAggregate::MAX_RECORDS, $a->records());
        self::assertSame([DmarcAggregate::MAX_RECORDS + 3, 3], [$a->messages, $a->overflow]);
        $xml = $a->xml('r.example', 'dmarc-reports@r.example', 'id', new \DateTimeImmutable('@0'), new \DateTimeImmutable('@86399'));
        self::assertStringContainsString('<error>3 messages left out', $xml);
    }

    /** Security first: any event data either stays out or gives XML that parses, with only checked values in it. */
    public function testFuzzedEvents(): void
    {
        $values = [null, true, false, 0, -1, '', 'pass', 'fail', 'none', 'quarantine', 'reject', 'r', 's', 'bank.example', 'BANK.example.', '<x>', "a\x00b", '&amp;', ']]>', str_repeat('a', 300), [], ['p' => 'reject'], '192.0.2.1', '::1'];
        $keys = ['result', 'from_domain', 'policy_domain', 'disposition', 'spf_aligned', 'dkim_aligned', 'published'];
        mt_srand(4490);
        $a = new DmarcAggregate('bank.example');
        for ($i = 0; $i < 3000; $i++) {
            $r = self::dmarcResult();
            foreach ($keys as $k) {
                if (mt_rand(0, 3) === 0) {
                    $r[$k] = $values[mt_rand(0, count($values) - 1)];
                }
            }
            if (is_array($r['published']) && mt_rand(0, 2) === 0) {
                $r['published'][['p', 'sp', 'np', 'adkim', 'aspf', 't'][mt_rand(0, 5)]] = $values[mt_rand(0, count($values) - 1)];
            }
            $spf = ['result' => $values[mt_rand(0, count($values) - 1)], 'identity' => $values[mt_rand(0, count($values) - 1)], 'domain' => $values[mt_rand(0, count($values) - 1)]];
            $dkim = ['signatures' => [['domain' => $values[mt_rand(0, count($values) - 1)], 'selector' => $values[mt_rand(0, count($values) - 1)], 'result' => $values[mt_rand(0, count($values) - 1)]]]];
            $ip = $values[mt_rand(0, count($values) - 1)];
            $a->add($r, is_string($ip) ? $ip : '', $spf, $dkim, null, false);
        }
        if ($a->messages > 0) {
            $xml = $a->xml('r.example', 'dmarc-reports@r.example', 'id', new \DateTimeImmutable('@0'), new \DateTimeImmutable('@86399'));
            self::assertNotFalse(simplexml_load_string($xml));
            self::assertStringNotContainsString('<x>', $xml);
            self::assertStringNotContainsString("\x00", $xml);
        }
    }
}
