<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailServerHealth;

/**
 * The platform's own mail trace in the admin UI (#1551): an operator lists the connections and the messages that
 * reached no tenant, searches by an address, opens one as a timeline; a tenant's owner reaches neither page.
 */
final class PlatformMailTracePagesTest extends AppTestCase
{
    private const string CONN = 'tr_HIJKLMNOPQRSTUVWXYZ234567A';

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    /** @param array<string, mixed> $data @return array<string, mixed> */
    private static function event(string $trace, int $seq, string $at, string $event, array $data = [], string $address = ''): array
    {
        return array_filter(['trace_id' => $trace, 'seq' => $seq, 'at' => $at, 'event' => $event, 'address' => $address], static fn ($v): bool => $v !== '')
            + ['data' => (object) $data];
    }

    private function seed(): void
    {
        $c = self::CONN;
        $events = json_decode((string) json_encode([
            self::event($c, 1, '2026-12-06T12:00:00Z', 'connected', ['remote_ip' => '192.0.2.50', 'listener' => 'smtp']),
            self::event($c, 2, '2026-12-06T12:00:00.100Z', 'helo', ['name' => 'scanner.example.org', 'esmtp' => true]),
            self::event("$c.1", 1, '2026-12-06T12:00:01Z', 'mail_from', [], 'scanner@example.org'),
            self::event("$c.1", 2, '2026-12-06T12:00:02Z', 'rcpt', ['code' => 550, 'reason' => 'No such user'], 'nobody@mail.example.com'),
            self::event("$c.1", 3, '2026-12-06T12:00:03Z', 'rejected', ['code' => 554]),
        ], JSON_UNESCAPED_SLASHES), false);
        self::assertIsArray($events);
        self::assertSame(0, $this->services->mailTrace()->ingest($events)['skipped']);
    }

    public function testOperatorsListSearchAndOpenThePlatformsTrace(): void
    {
        $this->seed();
        $op = $this->operatorSession();

        $list = $this->browser($op, 'GET', '/platform/mail-traces');
        self::assertSame(200, $list->status, $list->body);
        $x = $this->dom($list);
        self::assertContains('Platform mail trace', $this->texts($x, '//nav//a'));
        $row = $this->texts($x, "//tr[@data-row='" . self::CONN . "']/td");
        self::assertSame(['192.0.2.50', '1', 'Refused', '5'], array_slice($row, 1));

        $none = $this->dom($this->browser($op, 'GET', '/platform/mail-traces', query: ['address' => 'someone@example.net']));
        self::assertCount(0, $none->query('//tr[@data-row]'));
        self::assertCount(1, $this->dom($this->browser($op, 'GET', '/platform/mail-traces', query: ['address' => 'scanner@example.org']))->query('//tr[@data-row]'));
        $bad = $this->browser($op, 'GET', '/platform/mail-traces', query: ['address' => 'not-an-address']);
        self::assertSame(422, $bad->status);

        $open = $this->browser($op, 'GET', '/platform/mail-traces', query: ['trace' => self::CONN . '.1']);
        self::assertSame([303, '/platform/mail-traces/' . self::CONN . '.1'], [$open->status, $open->headers['Location'] ?? null]);
        $page = $this->dom($this->browser($op, 'GET', '/platform/mail-traces/' . self::CONN . '.1'));
        self::assertSame(['connected', 'helo', 'mail_from', 'rcpt', 'rejected'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//*[@data-timeline]/li/@data-event') ?: [])));
        self::assertStringContainsString('nobody@mail.example.com', implode(' ', $this->texts($page, '//*[@data-says]')));
        self::assertSame(404, $this->browser($op, 'GET', '/platform/mail-traces/tr_ZZZZZZZZZZZZZZZZZZZZZZZZZZ')->status);
    }

    /** #2358: the page says that traces are late, since when and why, and nothing while they are on time. */
    public function testThePageSaysWhenTracesAreLate(): void
    {
        $op = $this->operatorSession();
        $notice = fn (): array => $this->texts($this->dom($this->browser($op, 'GET', '/platform/mail-traces')), '//*[@data-traces]');
        self::assertSame([], $notice(), 'no mail server is set');

        $health = new FakeMailServerHealth();
        $this->services->useMailServerHealth($health);
        $health->answer['trace'] = ['state' => 'ok', 'shipping' => ['state' => 'ok', 'last_shipped_at' => '2026-12-03T11:59:00Z']];
        self::assertSame([], $notice());
        self::assertSame(['ok', null, null, null], $this->traceStatus());

        foreach ([
            'control_plane_away' => 'does not get a usable answer from this app',
            'control_plane_denied' => 'MAILSERVER_SERVICE_TOKEN must be the same on both',
            'control_plane_failing' => 'sets that one aside and sends the rest',
            'journal' => 'cannot read or write its trace journal',
        ] as $reason => $words) {
            $health->answer['trace']['shipping'] = ['state' => 'failing', 'late_since' => '2026-12-03T11:42:07.123456789Z', 'late_reason' => $reason, 'last_error' => 'marker-10.0.0.9'];
            self::assertSame(['late', '2026-12-03T11:42:07Z', $reason, null], $this->traceStatus());
            $says = $notice();
            self::assertCount(1, $says);
            self::assertStringContainsString('Mail traces are late. Some events since 3 Dec 2026, 11:42 UTC are not here yet', $says[0]);
            self::assertStringContainsString($words, $says[0]);
            // DATA-1: the mail server's own error stays in its log
            self::assertStringNotContainsString('marker', $this->browser($op, 'GET', '/platform/mail-traces')->body);
        }

        // an older mail server, and one that sends what it should not
        foreach ([[], ['late_since' => '<b>now</b>', 'late_reason' => 'marker']] as $extra) {
            $health->answer['trace']['shipping'] = ['state' => 'failing'] + $extra;
            self::assertSame(['late', null, null, null], $this->traceStatus());
            self::assertStringContainsString('Some events are not here yet', $notice()[0]);
            self::assertStringContainsString('does not say why', $notice()[0]);
        }
        foreach ([['state' => 'unavailable'], ['state' => 'ok', 'shipping' => ['state' => 'marker']], 'marker'] as $trace) {
            $health->answer['trace'] = $trace;
            self::assertSame(['unknown', null, null, 'not_reported'], $this->traceStatus());
            self::assertStringContainsString('does not report its traces', $notice()[0]);
        }
        $health->fail = true;
        self::assertSame(['unknown', null, null, 'not_answering'], $this->traceStatus());
        self::assertStringContainsString('did not answer', $notice()[0]);
    }

    /** @return array{0: string, 1: ?string, 2: ?string, 3: ?string} state, since, reason and unknown_reason, as an operator gets them */
    private function traceStatus(): array
    {
        $r = $this->call($this->operatorActor(), 'platform_mail_trace_status.get');
        self::assertSame(200, $r->status);
        $this->assertMatchesResponseSchema('platform_mail_trace_status.get', 200, $r->body);
        $body = (array) $r->body;
        return [$body['state'], $body['since'], $body['reason'], $body['unknown_reason']];
    }

    public function testOnlyOperatorsAreToldWhetherTracesAreLate(): void
    {
        $health = new FakeMailServerHealth();
        $this->services->useMailServerHealth($health);
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        self::assertSame(403, $this->httpAs($owner, 'GET', '/v1/platform/mail-trace-status')->status);
        self::assertSame(403, $this->http('GET', '/v1/platform/mail-trace-status', $this->key($tenant)['secret'])->status);
        self::assertSame(401, $this->http('GET', '/v1/platform/mail-trace-status')->status);
        self::assertSame(0, $health->calls);
        self::assertSame(200, $this->httpAs($this->operatorSession(), 'GET', '/v1/platform/mail-trace-status')->status);
    }

    public function testATenantsOwnerReachesNeitherPage(): void
    {
        $this->seed();
        $owner = $this->signIn($this->member($this->tenant('Acme'), 'owner', 'owner@example.com'));
        foreach (['/platform/mail-traces', '/platform/mail-traces/' . self::CONN] as $path) {
            $r = $this->browser($owner, 'GET', $path);
            self::assertSame(403, $r->status, $path);
            self::assertStringNotContainsString('192.0.2.50', $r->body);
            self::assertStringNotContainsString('scanner@example.org', $r->body);
        }
        self::assertNotContains('Platform mail trace', $this->texts($this->dom($this->browser($owner, 'GET', '/profile')), '//nav//a'));
    }
}
