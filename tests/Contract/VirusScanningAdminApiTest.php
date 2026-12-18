<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Usage\UsageRecorder;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeHeldMail;
use Mailkern\Tests\Support\FakeMailServerHealth;

/**
 * Virus scanning in the control plane's API (docs/VIRUS-SCANNING.md section 8, slice V5): the scanner's state read
 * from mk-mail's health (virus_scanner.get), a hold's reason and names and the release of a virus hold (D25: the
 * second confirmation, no allow, audited with the names), the usage metrics counted when the trace comes in, and the
 * trace search's virus outcome. mk-mail is a fake here; the e2e suite runs a real one with clamd.
 */
final class VirusScanningAdminApiTest extends AppTestCase
{
    private const string NAME = 'Mailkern.Test.EICAR.UNOFFICIAL';

    private FakeHeldMail $mail;
    private FakeMailServerHealth $health;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeHeldMail();
        $this->services->useHeldMail($this->mail);
        $this->health = new FakeMailServerHealth();
        $this->services->useMailServerHealth($this->health);
    }

    public function testTheScannersState(): void
    {
        $tenant = $this->tenant('Acme');
        $key = $this->key($tenant, [Scope::SPAM_READ], 'Spam reader')['secret'];

        // no scanner on the mail server: off, nothing scanned
        $off = $this->http('GET', '/v1/virus-scanner', $key);
        self::assertSame(200, $off->status, $off->body);
        $this->assertMatchesResponseSchema('virus_scanner.get', 200, $off->data());
        self::assertSame([false, 'off', null], [$off->data()['available'], $off->data()['state'], $off->data()['engine']]);

        // working, signatures three days old: the warning comes through
        $this->health->scannerOk(3 * 86400, ['scan_signatures_stale']);
        $ok = $this->http('GET', '/v1/virus-scanner', $key)->data();
        $this->assertMatchesResponseSchema('virus_scanner.get', 200, $ok);
        self::assertSame([true, 'ok', 'clamav', 'ClamAV 1.5.5', '28196', '2026-12-07T06:25:42Z', 3 * 86400, ['scan_signatures_stale']],
            [$ok['available'], $ok['state'], $ok['scanner'], $ok['engine'], $ok['signatures'], $ok['signatures_date'], $ok['signatures_age_seconds'], $ok['warnings']]);

        // what mk-mail sends is checked: an engine with a control character, a warning nobody knows, a bad time
        $this->health->answer['virus_scanning'] = ['scanner' => 'clamav', 'state' => 'ok', 'engine' => "ClamAV\x07 1.5.5", 'signatures' => str_repeat('9', 40),
            'signatures_date' => 'yesterday', 'signatures_age_seconds' => -5, 'checked_at' => '2026-12-07T10:00:00Z', 'warnings' => ['<script>', 'scan_unreachable', 'scan_unreachable']];
        $odd = $this->http('GET', '/v1/virus-scanner', $key)->data();
        $this->assertMatchesResponseSchema('virus_scanner.get', 200, $odd);
        self::assertSame([null, null, null, null, ['scan_unreachable']], [$odd['engine'], $odd['signatures'], $odd['signatures_date'], $odd['signatures_age_seconds'], $odd['warnings']]);
        $this->health->answer['virus_scanning'] = ['state' => 'exploded'];
        self::assertSame([true, 'unknown'], [($u = $this->http('GET', '/v1/virus-scanner', $key)->data())['available'], $u['state']]);

        // away: no engine, how long
        $this->health->answer['virus_scanning'] = ['scanner' => 'clamav', 'state' => 'unreachable', 'engine' => 'ClamAV 1.5.5', 'unreachable_seconds' => 400, 'checked_at' => '2026-12-07T10:00:00Z', 'warnings' => ['scan_unreachable']];
        $away = $this->http('GET', '/v1/virus-scanner', $key)->data();
        self::assertSame(['unreachable', null, 400, ['scan_unreachable']], [$away['state'], $away['engine'], $away['unreachable_seconds'], $away['warnings']]);

        // the mail server cannot be asked: unknown, never an error
        $this->health->fail = true;
        $gone = $this->http('GET', '/v1/virus-scanner', $key);
        self::assertSame([200, null, 'unknown'], [$gone->status, $gone->data()['available'], $gone->data()['state']]);
        $this->health->fail = false;

        // who may read it: spam:read in the tenant named; operators without one
        self::assertSame(403, $this->http('GET', '/v1/virus-scanner', $this->key($tenant, [Scope::USAGE_READ], 'Usage only')['secret'])->status);
        $member = $this->signIn($this->member($tenant, 'member'));
        self::assertSame(422, $this->httpAs($member, 'GET', '/v1/virus-scanner')->status, 'a member names the tenant');
        self::assertSame(200, $this->httpAs($member, 'GET', '/v1/virus-scanner', query: ['tenant' => $tenant->publicId])->status);
        $other = $this->tenant('Other');
        self::assertSame(404, $this->httpAs($member, 'GET', '/v1/virus-scanner', query: ['tenant' => $other->publicId])->status);
        self::assertSame(200, $this->httpAs($this->operatorSession(), 'GET', '/v1/virus-scanner')->status);
    }

    public function testAVirusHoldAndItsRelease(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $this->held($tenant, $mailbox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1', str_repeat('cd', 16), virus: false);
        $this->held($tenant, $mailbox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2', str_repeat('ef', 16), virus: true);
        $key = $this->key($tenant, [Scope::QUARANTINE_READ, Scope::QUARANTINE_WRITE, Scope::SPAM_READ, Scope::SPAM_WRITE], 'Quarantine key')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/quarantine";

        $all = $this->http('GET', $path, $key);
        $this->assertMatchesResponseSchema('quarantine.list', 200, $all->data());
        self::assertSame([['virus', [self::NAME]], ['spam', []]], array_map(static fn (array $h): array => [$h['reason'], $h['virus_names']], $all->data()['data']));
        $virus = $this->http('GET', $path, $key, query: ['reason' => 'virus'])->data()['data'];
        self::assertSame(['tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2'], array_column($virus, 'trace_id'));
        self::assertSame(['tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1'], array_column($this->http('GET', $path, $key, query: ['reason' => 'spam'])->data()['data'], 'trace_id'));
        self::assertSame(422, $this->http('GET', $path, $key, query: ['reason' => 'malware'])->status);
        self::assertSame(['virus', 'quarantine'], $this->db->column('SELECT verdict FROM mail_quarantine ORDER BY id DESC'));
        $id = $virus[0]['id'];

        // not without the second confirmation, and never with an allow; mk-mail is not asked
        self::assertSame([409, 'virus_confirmation_required'], [($r = $this->http('POST', "$path/$id/release", $key, (object) []))->status, $r->data()['code'] ?? null]);
        self::assertStringContainsString(self::NAME, (string) $r->data()['detail']);
        self::assertSame([409, 'virus_allow_sender'], [($r = $this->http('POST', "$path/$id/release", $key, ['allow_sender' => true, 'confirm_virus' => true]))->status, $r->data()['code'] ?? null]);
        self::assertSame([], $this->mail->calls);
        self::assertSame('held', $this->db->value('SELECT state FROM mail_quarantine WHERE public_id = ?', [$id]));

        // confirmed: released, audited with what was found
        $this->mail->answers[] = ['status' => 200, 'body' => ['folder' => 'f-inbox', 'uid' => 9]];
        $released = $this->http('POST', "$path/$id/release", $key, ['confirm_virus' => true]);
        self::assertSame(200, $released->status, $released->body);
        $this->assertMatchesResponseSchema('quarantine.release', 200, $released->data());
        self::assertSame(['released', 'virus', null], [$released->data()['held_message']['state'], $released->data()['held_message']['reason'], $released->data()['sender_rule_id']]);
        $audit = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE tenant_id = ? AND action = 'quarantine.released'", [$tenant->id]), true);
        self::assertSame(['virus', [self::NAME], true, false], [$audit['reason'], $audit['virus_names'], $audit['confirmed'], $audit['allow_sender']]);

        // a spam hold is released as before, with or without the confirmation
        $spam = $this->http('GET', $path, $key, query: ['reason' => 'spam'])->data()['data'][0]['id'];
        $this->mail->answers[] = ['status' => 200, 'body' => ['folder' => 'f-inbox', 'uid' => 10]];
        self::assertSame(200, $this->http('POST', "$path/$spam/release", $key, ['allow_sender' => true])->status);
        self::assertArrayNotHasKey('reason', json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE tenant_id = ? AND action = 'quarantine.released' ORDER BY id DESC LIMIT 1", [$tenant->id]), true));
    }

    public function testTheUsageMetricsComeFromTheTrace(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $this->held($tenant, $mailbox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1', str_repeat('cd', 16), virus: true);
        $this->received($tenant, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2', ['result' => 'clean']);
        $this->received($tenant, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.3', ['result' => 'unscanned', 'reason' => 'timeout']);
        // a message sent by the mailbox, refused: its event names the sender's tenant
        $this->services->mailTrace()->ingest([
            (object) ['trace_id' => 'tr_BBCDEFGHIJKLMNOPQRSTUVWXYZ.1', 'seq' => 4, 'at' => '2026-12-07T11:00:00Z', 'event' => 'virus_verdict', 'tenant' => $tenant->publicId, 'address' => 'inbox@lists.example',
                'data' => (object) ['scanner' => 'clamav', 'result' => 'infected', 'names' => [self::NAME], 'outcome' => 'reject', 'direction' => 'outbound']],
        ]);
        // the same events again (mk-mail posts again after an outage): nothing counted twice
        $this->received($tenant, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2', ['result' => 'clean']);

        $count = fn (string $metric): int => $this->services->usageRecorder()->count($tenant->id, $metric, '2026-12-07');
        self::assertSame([3, 2, 1], [$count(UsageRecorder::VIRUS_SCANNED), $count(UsageRecorder::VIRUS_INFECTED), $count(UsageRecorder::VIRUS_UNSCANNED)]);
        // the trace says the same: three messages scanned with an answer, two infected
        self::assertSame(2, (int) $this->db->value("SELECT COUNT(*) FROM mail_trace_events WHERE tenant_id = ? AND event = 'virus_verdict' AND outcome = 'virus'", [$tenant->id]));
        // another tenant's message is never counted here
        $other = $this->tenant('Other');
        self::assertSame(0, $this->services->usageRecorder()->count($other->id, UsageRecorder::VIRUS_SCANNED, '2026-12-07'));

        $report = $this->http('GET', '/v1/usage', $this->key($tenant, [Scope::USAGE_READ], 'Usage')['secret'], query: ['metric' => 'virus_infected', 'from' => '2026-12-01', 'to' => '2026-12-07']);
        self::assertSame(200, $report->status, $report->body);
    }

    public function testTheTraceSearchFindsAVirus(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $this->held($tenant, $mailbox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1', str_repeat('cd', 16), virus: true);
        $this->received($tenant, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2', ['result' => 'clean']);
        $key = $this->key($tenant, [Scope::MAIL_TRACES_READ], 'Traces')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/mail-traces";
        $found = $this->http('GET', $path, $key, query: ['outcome' => 'virus']);
        self::assertSame(200, $found->status, $found->body);
        $this->assertMatchesResponseSchema('mail_traces.search', 200, $found->data());
        self::assertSame([['tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1', true, 'quarantine']], array_map(static fn (array $t): array => [$t['trace_id'], $t['virus'], $t['outcome']], $found->data()['data']));
        $all = $this->http('GET', $path, $key)->data()['data'];
        self::assertSame([false, true], array_column($all, 'virus'));
    }

    public function testOverMcp(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $this->held($tenant, $mailbox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1', str_repeat('cd', 16), virus: true);
        $this->health->scannerOk();
        $key = $this->key($tenant, [Scope::QUARANTINE_READ, Scope::QUARANTINE_WRITE, Scope::SPAM_READ], 'Agent key');
        $call = function (string $name, array $arguments) use ($key): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $key['actor']);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $scanner = $call('virus_scanner_get', []);
        self::assertFalse($scanner['isError'] ?? false, json_encode($scanner) ?: '');
        self::assertSame('ok', $scanner['structuredContent']['state']);
        $id = $call('quarantine_list', ['tenant' => $tenant->publicId, 'reason' => 'virus'])['structuredContent']['data'][0]['id'] ?? '';
        self::assertTrue($call('quarantine_release', ['tenant' => $tenant->publicId, 'held' => $id])['isError'] ?? false, 'an agent confirms too');
        $this->mail->answers[] = ['status' => 200, 'body' => ['folder' => 'f-inbox', 'uid' => 1]];
        $released = $call('quarantine_release', ['tenant' => $tenant->publicId, 'held' => $id, 'confirm_virus' => true]);
        self::assertSame('released', $released['structuredContent']['held_message']['state'] ?? null, json_encode($released) ?: '');
    }

    /** A live mailbox inbox@lists.example of the tenant; returns its id. */
    private function mailbox(Tenant $tenant): string
    {
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'lists.example', Actor::system());
        $directory->addMailbox($tenant, 'inbox@lists.example', 'mailkern-mailbox-password', Actor::system());
        return (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['inbox@lists.example']);
    }

    /** The trace events of a message held for the mailbox, for spam or for a virus, as mk-mail posts them since V3. */
    private function held(Tenant $tenant, string $mailbox, string $trace, string $blob, bool $virus): void
    {
        $store = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$mailbox]);
        $this->services->mailTrace()->ingest([
            (object) ['trace_id' => $trace, 'seq' => 1, 'at' => '2026-12-07T10:00:00Z', 'event' => 'mail_from', 'address' => 'someone@sender.example', 'data' => (object) ['code' => 250]],
            (object) ['trace_id' => $trace, 'seq' => 2, 'at' => '2026-12-07T10:00:01Z', 'event' => 'rcpt', 'address' => 'inbox@lists.example', 'data' => (object) ['code' => 250]],
            (object) ['trace_id' => $trace, 'seq' => 3, 'at' => '2026-12-07T10:00:02Z', 'event' => 'virus_verdict', 'data' => $virus
                ? (object) ['scanner' => 'clamav', 'engine' => 'ClamAV 1.5.5', 'signatures' => '28196', 'result' => 'infected', 'names' => [self::NAME], 'bytes' => 900, 'took_ms' => 23, 'outcome' => 'quarantine', 'direction' => 'inbound']
                : (object) ['scanner' => 'clamav', 'engine' => 'ClamAV 1.5.5', 'signatures' => '28196', 'result' => 'clean', 'bytes' => 900, 'took_ms' => 20, 'outcome' => 'accept', 'direction' => 'inbound']],
            (object) ['trace_id' => $trace, 'seq' => 4, 'at' => '2026-12-07T10:00:02Z', 'event' => 'spam_verdict', 'data' => (object) ['score' => '12.5', 'outcome' => 'quarantine', 'message_id' => 'held@sender.example']],
            (object) ['trace_id' => $trace, 'seq' => (1 << 20) + 1, 'at' => '2026-12-07T10:00:03Z', 'event' => 'quarantined', 'tenant' => $tenant->publicId,
                'data' => (object) (['mailbox' => $store, 'blob' => $blob, 'blob_size' => 321, 'verdict' => 'quarantine'] + ($virus ? ['reason' => 'virus', 'names' => [self::NAME]] : ['reason' => 'spam']))],
        ]);
    }

    /**
     * A message received for the mailbox and scanned.
     *
     * @param array<string, mixed> $scan
     */
    private function received(Tenant $tenant, string $trace, array $scan): void
    {
        $this->services->mailTrace()->ingest([
            (object) ['trace_id' => $trace, 'seq' => 1, 'at' => '2026-12-07T10:00:00Z', 'event' => 'mail_from', 'address' => 'someone@sender.example', 'data' => (object) ['code' => 250]],
            (object) ['trace_id' => $trace, 'seq' => 2, 'at' => '2026-12-07T10:00:01Z', 'event' => 'rcpt', 'address' => 'inbox@lists.example', 'data' => (object) ['code' => 250]],
            (object) ['trace_id' => $trace, 'seq' => 3, 'at' => '2026-12-07T10:00:02Z', 'event' => 'virus_verdict', 'data' => (object) (['scanner' => 'clamav', 'outcome' => 'accept', 'direction' => 'inbound'] + $scan)],
        ]);
    }
}
