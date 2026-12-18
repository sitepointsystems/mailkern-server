<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

/**
 * DMARC and TLS reports read in against a real mk-mail (M6.5, work item #455; docs/MAILSERVER.md section 8, test 25).
 * A report mailed to a mailbox is stored as it came, read by mk-mail within its limits and posted to the control
 * plane, which keeps it once and only about the tenant's own domain; a packed bomb is refused and the mail still
 * delivered.
 */
final class InboundReportLiveTest extends MailserverLiveCase
{
    private const string SENDER = 'noreply-dmarc@receiver.mailkern-e2e.example';

    private function reportMail(string $to, string $domain, string $reportId, string $xml): string
    {
        $packed = (string) gzencode($xml);
        return 'From: ' . self::SENDER . "\r\nTo: $to\r\nDate: " . gmdate('D, j M Y H:i:s') . " +0000\r\n"
            . 'Message-ID: <' . bin2hex(random_bytes(8)) . "@receiver.mailkern-e2e.example>\r\n"
            . "Subject: Report Domain: $domain Submitter: receiver.mailkern-e2e.example Report-ID: <$reportId>\r\n"
            . "MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n"
            . "--b\r\nContent-Type: text/plain\r\n\r\nThis is an aggregate report.\r\n"
            . "--b\r\nContent-Type: application/gzip; name=\"receiver!$domain!1!2.xml.gz\"\r\nContent-Transfer-Encoding: base64\r\n"
            . "Content-Disposition: attachment; filename=\"receiver!$domain!1!2.xml.gz\"\r\n\r\n"
            . chunk_split(base64_encode($packed), 76, "\r\n") . "--b--\r\n";
    }

    private static function xml(string $domain, string $reportId): string
    {
        $begin = time() - 86400;
        return '<?xml version="1.0" encoding="UTF-8"?><feedback xmlns="urn:ietf:params:xml:ns:dmarc-2.0"><report_metadata>'
            . "<org_name>receiver.mailkern-e2e.example</org_name><report_id>$reportId</report_id>"
            . "<date_range><begin>$begin</begin><end>" . ($begin + 86400) . '</end></date_range></report_metadata>'
            . "<policy_published><domain>$domain</domain><p>none</p></policy_published>"
            . '<record><row><source_ip>192.0.2.10</source_ip><count>7</count><policy_evaluated><disposition>none</disposition><dkim>pass</dkim><spf>fail</spf></policy_evaluated></row>'
            . "<identifiers><header_from>$domain</header_from></identifiers></record>"
            . '<record><row><source_ip>198.51.100.4</source_ip><count>2</count><policy_evaluated><disposition>none</disposition><dkim>fail</dkim><spf>fail</spf></policy_evaluated></row>'
            . "<identifiers><header_from>$domain</header_from></identifiers></record></feedback>";
    }

    /**
     * 25. A report is read in once, about the tenant's own domain only; a bomb is refused and the mail kept.
     */
    public function testDmarcReportsAreReadIn(): void
    {
        $domain = 'reports.mailkern-e2e.example';
        $t = $this->tenantWithMailboxes($domain, 'Reports', ['dmarc']);
        [$mb] = $t['mailboxes'];
        $tenantId = (int) $this->db->value('SELECT id FROM tenants WHERE public_id = ?', [$t['tenant']]);
        $count = fn (): int => (int) $this->db->value('SELECT COUNT(*) FROM mail_inbound_reports WHERE tenant_id = ?', [$tenantId]);

        $this->deliver(self::SENDER, $mb['address'], $t['store'], $mb['store'], $this->reportMail($mb['address'], $domain, 'e2e-1', self::xml($domain, 'e2e-1')));
        $this->waitFor(fn (): bool => $count() === 1, 'the report in the control plane', 60);
        $row = $this->db->row('SELECT * FROM mail_inbound_reports WHERE tenant_id = ?', [$tenantId]);
        self::assertNotNull($row);
        self::assertSame(['dmarc', $domain, 9, 7, 2], [$row['kind'], $row['policy_domain'], (int) $row['messages'], (int) $row['passed'], (int) $row['failed']]);
        $rows = json_decode((string) $row['summary_rows'], true, 4, JSON_THROW_ON_ERROR);
        self::assertSame(['192.0.2.10', '198.51.100.4'], array_column($rows, 'source_ip'));

        // the same report again, one about someone else's domain, and a bomb: all three delivered, none kept
        $this->deliver(self::SENDER, $mb['address'], $t['store'], $mb['store'], $this->reportMail($mb['address'], $domain, 'e2e-1', self::xml($domain, 'e2e-1')));
        $this->deliver(self::SENDER, $mb['address'], $t['store'], $mb['store'], $this->reportMail($mb['address'], 'someone-else.example', 'e2e-2', self::xml('someone-else.example', 'e2e-2')));
        $bomb = '<feedback>' . str_repeat(' ', 8 << 20) . '</feedback>';
        $this->deliver(self::SENDER, $mb['address'], $t['store'], $mb['store'], $this->reportMail($mb['address'], $domain, 'e2e-3', $bomb));
        self::assertCount(4, $this->storedMessages($t['store'], $mb['store']), 'every message is in the mailbox as it came');
        $this->waitFor(function (): bool {
            $health = json_decode((string) @file_get_contents("http://{$this->host}:8025/healthz"), true);
            $in = is_array($health) ? ($health['delivery']['reports_in'] ?? []) : [];
            return ($in['refused'] ?? 0) >= 1 && ($in['queued'] ?? 1) === 0 && ($in['not_kept'] ?? 0) >= 2;
        }, 'mk-mail to refuse the bomb and to post the other two', 60);
        self::assertSame(1, $count());
    }
}
