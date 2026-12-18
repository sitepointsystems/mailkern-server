<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Jobs\Tasks\DmarcReportTask;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * DMARC aggregate reports out (M5.6, work item #449): from the tenant's mail trace to a gzipped RFC 9990 report sent
 * through its own SES, once per policy domain and day; the reasons a report is not sent; DNS that does not answer.
 */
final class DmarcReportServiceTest extends AppTestCase
{
    use SendingFixtures;

    private int $traces = 0;

    private function dns(): FakeDnsResolver
    {
        $dns = $this->services->dnsResolver();
        self::assertInstanceOf(FakeDnsResolver::class, $dns);
        return $dns;
    }

    /** A tenant that sends from news-published.example, with DMARC reports on. */
    private function reportingTenant(bool $on = true): Tenant
    {
        $tenant = $this->tenant('Receiver');
        $this->readyToSend($tenant);
        if ($on) {
            $this->services->spamPolicyService()->update($this->operatorActor(), $tenant->publicId, 0, ['dmarc_reports' => true]);
        }
        return $tenant;
    }

    /**
     * One message received for the tenant over port 25, as mk-mail traces it: its connection's connected event, then
     * spf, dkim, dmarc, spam_verdict, and accepted and stored (or rejected).
     *
     * @param list<array<string, mixed>> $results the dmarc event's results
     */
    private function received(Tenant $tenant, string $at, string $ip, array $results, string $verdict = 'accept'): void
    {
        $n = ++$this->traces;
        $alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
        $connection = 'tr_' . str_repeat('A', 24) . $alphabet[intdiv($n, 32) % 32] . $alphabet[$n % 32];
        $message = $connection . '.1';
        $event = static fn (string $trace, int $seq, string $name, array $data, string $tenantId = ''): object => (object) [
            'trace_id' => $trace, 'seq' => $seq, 'at' => $at, 'event' => $name, 'tenant' => $tenantId,
            'data' => json_decode((string) json_encode($data)),
        ];
        $events = [
            $event($connection, 1, 'connected', ['remote_ip' => $ip, 'remote_port' => 40000, 'listener' => '0.0.0.0:25', 'submission' => false, 'tls' => false]),
            $event($message, 1, 'spf', ['result' => 'pass', 'identity' => 'mailfrom', 'domain' => 'bounces.bank.example', 'mechanism' => 'ip4', 'lookups' => 1, 'void_lookups' => 0]),
            $event($message, 2, 'dkim', ['signatures' => [['domain' => 'bank.example', 'selector' => 's1', 'algorithm' => 'rsa-sha256', 'result' => 'pass', 'reason' => '']]]),
            $event($message, 3, 'dmarc', ['results' => $results, 'lookups' => 2]),
            $event($message, 4, 'spam_verdict', ['score' => '0.0', 'rules' => [], 'outcome' => $verdict, 'header_fields' => 5, 'defects' => []]),
        ];
        $events[] = $event($message, 5, 'accepted', ['code' => 250, 'status' => '2.0.0', 'reason' => 'ok']);
        $events[] = $event($message, (1 << 20) + 1, 'stored', ['folder' => 'INBOX', 'verdict' => $verdict], $tenant->publicId);
        $result = $this->services->mailTrace()->ingest($events);
        self::assertSame(0, $result['skipped'], 'every event is valid');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM mail_trace_events WHERE tenant_id = ? AND trace_id = ? AND event = 'connected'", [$tenant->id, $connection]), 'the connection reached the tenant');
    }

    /** @return array<string, mixed> */
    private static function dmarcResult(string $from, string $result = 'pass', string $disposition = 'none', bool $dkim = true, ?array $published = null): array
    {
        return [
            'result' => $result, 'from_domain' => $from, 'policy_domain' => $from, 'org_domain' => $from, 'policy' => 'quarantine',
            'disposition' => $disposition, 'spf_aligned' => false, 'dkim_aligned' => $dkim, 'reason' => '',
            'published' => $published ?? ['p' => 'quarantine', 'sp' => '', 'np' => '', 'adkim' => 'r', 'aspf' => 'r', 't' => false],
        ];
    }

    private function hash(string $email): string
    {
        return (string) $this->services->suppressionList()->hashOf($email);
    }

    private function now(string $at = '2026-12-03 12:00:00'): \DateTimeImmutable
    {
        return new \DateTimeImmutable($at, new \DateTimeZone('UTC'));
    }

    /** The gzipped XML attached to a stored message, decoded. */
    private function attachment(int $messageId): \SimpleXMLElement
    {
        $mime = $this->services->messageRepository()->bodyMime((int) $this->db->value('SELECT body_id FROM messages WHERE id = ?', [$messageId]));
        self::assertMatchesRegularExpression('/Content-Type: application\/gzip; name="news-published\.example!bank\.example!1796169600!1796255999!mk20261202\.[0-9a-f]{24}\.xml\.gz"/', $mime);
        self::assertSame(1, preg_match('/Content-Transfer-Encoding: base64\r\n\r\n([A-Za-z0-9+\/=\r\n]+)\r\n--/', $mime, $m));
        $xml = gzdecode((string) base64_decode(str_replace("\r\n", '', $m[1]), true));
        self::assertIsString($xml);
        $doc = simplexml_load_string($xml);
        self::assertNotFalse($doc);
        $doc->registerXPathNamespace('d', 'urn:ietf:params:xml:ns:dmarc-2.0');
        return $doc;
    }

    public function testOneReportPerDomainAndDayGoesToItsAddresses(): void
    {
        $tenant = $this->reportingTenant();
        $this->dns()
            ->publish('_dmarc.bank.example', 'TXT', ['v=DMARC1; p=quarantine; rua=mailto:dmarc@bank.example,mailto:agg@reports.example!10m,mailto:third@bank.example'])
            ->publish('bank.example._report._dmarc.reports.example', 'TXT', ['v=DMARC1'])
            ->publish('_dmarc.quiet.example', 'TXT', ['v=DMARC1; p=none']);
        for ($i = 0; $i < 3; $i++) {
            $this->received($tenant, '2026-12-02T08:0' . $i . ':00Z', '192.0.2.10', [self::dmarcResult('bank.example')]);
        }
        $this->received($tenant, '2026-12-02T09:00:00Z', '198.51.100.7', [self::dmarcResult('bank.example', 'fail', 'quarantine', false)], 'tag');
        $this->received($tenant, '2026-12-02T10:00:00Z', '198.51.100.8', [self::dmarcResult('quiet.example')]);
        $this->received($tenant, '2026-12-02T11:00:00Z', '198.51.100.9', [['result' => 'none', 'from_domain' => 'nopolicy.example', 'policy_domain' => '', 'org_domain' => '', 'policy' => 'none', 'disposition' => 'none', 'spf_aligned' => false, 'dkim_aligned' => false, 'reason' => 'no DMARC policy']]);
        $this->received($tenant, '2026-12-03T01:00:00Z', '192.0.2.10', [self::dmarcResult('bank.example')]); // today: not yet

        $count = $this->services->dmarcReportService()->run($this->now());
        self::assertSame(['sent' => 1, 'skipped' => 1, 'failed' => 0, 'waiting' => 0], $count);

        // one message per address, from dmarc-reports@ the tenant's sending domain, in its ledger
        $messages = $this->db->rows('SELECT id, from_email, subject, to_email_hash FROM messages WHERE tenant_id = ? ORDER BY id', [$tenant->id]);
        self::assertCount(2, $messages);
        self::assertSame('dmarc-reports@news-published.example', $messages[0]['from_email']);
        self::assertMatchesRegularExpression('/^Report Domain: bank\.example Submitter: news-published\.example Report-ID: <mk20261202\.[0-9a-f]{24}>$/', (string) $messages[0]['subject']);
        self::assertEqualsCanonicalizing([$this->hash('dmarc@bank.example'), $this->hash('agg@reports.example')], array_column($messages, 'to_email_hash'));

        $doc = $this->attachment((int) $messages[0]['id']);
        $v = static fn (string $path): array => array_map('strval', $doc->xpath($path) ?: []);
        self::assertSame(['bank.example'], $v('//d:policy_published/d:domain'));
        self::assertSame(['news-published.example'], $v('//d:report_metadata/d:org_name'));
        self::assertSame(['3', '1'], $v('//d:record/d:row/d:count'));
        self::assertSame(['192.0.2.10', '198.51.100.7'], $v('//d:record/d:row/d:source_ip'));
        self::assertSame(['none', 'quarantine'], $v('//d:record/d:row/d:policy_evaluated/d:disposition'));
        self::assertSame(['pass', 'fail'], $v('//d:record/d:row/d:policy_evaluated/d:dkim'));

        $rows = $this->db->rows('SELECT policy_domain, day, messages, records, recipients, state, note, submission_id FROM mail_dmarc_reports WHERE tenant_id = ? ORDER BY policy_domain', [$tenant->id]);
        self::assertSame(['bank.example', '2026-12-02', 4, 2, 2, 'sent'], [$rows[0]['policy_domain'], $rows[0]['day'], (int) $rows[0]['messages'], (int) $rows[0]['records'], (int) $rows[0]['recipients'], $rows[0]['state']]);
        self::assertSame('Sent to 2 addresses from dmarc-reports@news-published.example.', $rows[0]['note']);
        self::assertStringStartsWith('sub_', (string) $rows[0]['submission_id']);
        self::assertSame(['quiet.example', 'skipped'], [$rows[1]['policy_domain'], $rows[1]['state']]);
        self::assertStringContainsString('no rua mailto address', (string) $rows[1]['note']);
        foreach ($this->db->rows("SELECT detail FROM audit_events WHERE action LIKE 'dmarc_report.%'") as $a) {
            self::assertStringNotContainsString('@', (string) $a['detail'], 'counts and domains, never an address');
            self::assertStringNotContainsString('192.0.2', (string) $a['detail']);
        }

        // the next runs send nothing twice
        self::assertSame(['sent' => 0, 'skipped' => 0, 'failed' => 0, 'waiting' => 0], $this->services->dmarcReportService()->run($this->now('2026-12-03 18:00:00')));
        self::assertSame(2, (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ?', [$tenant->id]));
        // the day after, the 3rd is reported (one message), the 2nd is not again
        self::assertSame(1, $this->services->dmarcReportService()->run($this->now('2026-12-04 06:00:00'))['sent']);
        self::assertSame(3, (int) $this->db->value('SELECT COUNT(*) FROM mail_dmarc_reports WHERE tenant_id = ?', [$tenant->id]));
    }

    public function testWhyAReportIsNotSent(): void
    {
        $tenant = $this->reportingTenant();
        $this->dns()
            ->publish('_dmarc.outside.example', 'TXT', ['v=DMARC1; p=reject; rua=mailto:agg@reports.example'])
            ->publish('_dmarc.tiny.example', 'TXT', ['v=DMARC1; p=reject; rua=mailto:dmarc@tiny.example!100']);
        $this->received($tenant, '2026-12-02T08:00:00Z', '192.0.2.10', [self::dmarcResult('outside.example'), self::dmarcResult('tiny.example')]);
        $count = $this->services->dmarcReportService()->run($this->now());
        self::assertSame(['sent' => 0, 'skipped' => 2, 'failed' => 0, 'waiting' => 0], $count);
        $notes = $this->db->column('SELECT note FROM mail_dmarc_reports ORDER BY policy_domain');
        self::assertStringContainsString('_report._dmarc', (string) $notes[0], 'an address outside the domain that did not agree');
        self::assertStringContainsString('larger than every reporting address takes', (string) $notes[1]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages'));
    }

    public function testATenantWithoutItsOwnSendingOrWithReportsOff(): void
    {
        $off = $this->reportingTenant(on: false);
        $this->dns()->publish('_dmarc.bank.example', 'TXT', ['v=DMARC1; p=quarantine; rua=mailto:dmarc@bank.example']);
        $this->received($off, '2026-12-02T08:00:00Z', '192.0.2.10', [self::dmarcResult('bank.example')]);
        self::assertSame(['sent' => 0, 'skipped' => 0, 'failed' => 0, 'waiting' => 0], $this->services->dmarcReportService()->run($this->now()));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_dmarc_reports'));

        // Turning reports on needs a verified sending domain (#709); one lost after that is skipped at sending time.
        $unset = $this->tenant('No sending');
        $this->assertRefused(fn () => $this->services->spamPolicyService()->update($this->operatorActor(), $unset->publicId, 0, ['dmarc_reports' => true]), 409, 'sending_not_set_up');
        $this->db->insert('mail_spam_policies', ['tenant_id' => $unset->id, 'tag_score' => 50, 'quarantine_score' => 100, 'reject_score' => 150, 'dmarc_reports' => 1, 'quarantine_digest' => 'off', 'version' => 1, 'updated_at' => $this->db->now(), 'updated_by_label' => 'test']);
        $this->received($unset, '2026-12-02T08:00:00Z', '192.0.2.10', [self::dmarcResult('bank.example')]);
        self::assertSame(1, $this->services->dmarcReportService()->run($this->now())['skipped']);
        self::assertSame("The tenant's own sending is not set up: it has no verified sending domain.", $this->db->value('SELECT note FROM mail_dmarc_reports WHERE tenant_id = ?', [$unset->id]));
    }

    public function testDnsThatDoesNotAnswerIsTriedAgainThenGivenUp(): void
    {
        $tenant = $this->reportingTenant();
        $this->dns()->fail('_dmarc.bank.example', 'TXT');
        $this->received($tenant, '2026-12-02T08:00:00Z', '192.0.2.10', [self::dmarcResult('bank.example')]);
        $task = new DmarcReportTask($this->services->dmarcReportService(), $this->services->logger());
        self::assertSame('mail_dmarc_reports.send', $task->name());
        self::assertSame('sent 0, skipped 0, failed 0, waiting for DNS 1', $task->run($this->now()));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_dmarc_reports'));
        // more than 30 hours after the day ended: failed, and not tried again
        self::assertSame('sent 0, skipped 0, failed 1, waiting for DNS 0', $task->run($this->now('2026-12-04 07:00:00')));
        self::assertSame('failed', $this->db->value('SELECT state FROM mail_dmarc_reports'));
        self::assertSame('sent 0, skipped 0, failed 0, waiting for DNS 0', $task->run($this->now('2026-12-04 13:00:00')));
    }
}
