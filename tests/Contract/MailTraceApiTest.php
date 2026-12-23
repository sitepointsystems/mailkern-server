<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\MailTrace;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The mail trace in the control plane (M1.13, work item #415): mk-mail's events through POST
 * /internal/v1/trace-events, kept once each, attributed to the tenants a message reached and to no other; and the
 * tenant's read-only search and detail over HTTP and MCP, with mail_traces:read, for owners only. The request is
 * the Go client's example (mailserver/internal/controlplane/testdata/trace-events.json).
 */
final class MailTraceApiTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string CONN = 'tr_ABCDEFGHIJKLMNOPQRSTUV2345';
    private const string MSG = self::CONN . '.1';

    private OpenApi $internalSpec;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $this->internalSpec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
    }

    /** @param array<string, string> $headers */
    private function post(mixed $body, array $headers = [], ?string $token = self::TOKEN): Response
    {
        $h = array_change_key_case($headers) + ['content-type' => 'application/json'];
        if ($token !== null) {
            $h['authorization'] = 'Bearer ' . $token;
        }
        $raw = is_string($body) ? $body : json_encode($body, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES);
        return $this->services->httpKernel()->handle(new Request('POST', '/internal/v1/trace-events', 'int-' . bin2hex(random_bytes(4)), $h, [], $raw, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }

    private function assertInternal(int $status, Response $r): void
    {
        self::assertSame($status, $r->status, $r->body);
        $op = $this->internalSpec->operation('internalTraceEvents');
        self::assertArrayHasKey((string) $status, $op->responses);
        $errors = (new SchemaValidator())->errors(json_decode($r->body, false, 512, JSON_THROW_ON_ERROR), $op->responses[(string) $status]);
        self::assertSame([], $errors, json_encode($errors) . ' ' . $r->body);
    }

    /** @return list<array<string, mixed>> the Go client's example events */
    private static function example(): array
    {
        $file = dirname(__DIR__, 2) . '/mailserver/internal/controlplane/testdata/trace-events.json';
        return json_decode((string) file_get_contents($file), true, 32, JSON_THROW_ON_ERROR)['events'];
    }

    /** @param array<string, mixed> $data */
    private static function event(string $trace, int $seq, string $at, string $event, array $data = [], string $address = '', string $tenant = ''): array
    {
        return array_filter(['trace_id' => $trace, 'seq' => $seq, 'at' => $at, 'event' => $event, 'tenant' => $tenant, 'address' => $address], static fn ($v): bool => $v !== '')
            + ['data' => (object) $data];
    }

    private function mailTenant(string $name, string $domain, string $local): Tenant
    {
        $tenant = $this->tenant($name);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, $domain, Actor::system());
        $directory->addMailbox($tenant, "$local@$domain", 'mailkern-mailbox-password', Actor::system(), 5_000_000, null, ['imap', 'smtp']);
        return $this->services->tenantRepository()->byId($tenant->id) ?? self::fail('no tenant');
    }

    private function heldBy(Tenant $tenant, ?string $trace = null): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM mail_trace_events WHERE tenant_id = ?' . ($trace === null ? '' : ' AND trace_id = ?'), $trace === null ? [$tenant->id] : [$tenant->id, $trace]);
    }

    public function testIngestionKeepsEachEventOnceAndGivesItToTheTenantItReached(): void
    {
        $a = $this->mailTenant('Trace A', 'mail.example.com', 'one');
        $b = $this->mailTenant('Trace B', 'other.example.com', 'two');

        $first = $this->post(['events' => self::example()]);
        $this->assertInternal(200, $first);
        self::assertSame(['accepted' => 9, 'skipped' => 0], $first->data());
        // The answer is the Go client's example answer.
        $answer = json_decode((string) file_get_contents(dirname(__DIR__, 2) . '/mailserver/internal/controlplane/testdata/trace-events-result.json'), true, 4, JSON_THROW_ON_ERROR);
        self::assertSame($answer, $first->data());

        // The message reached tenant A (an accepted recipient is its mailbox): its 7 events and its connection's 2.
        self::assertSame([7, 2, 0], [$this->heldBy($a, self::MSG), $this->heldBy($a, self::CONN), $this->heldBy($b)]);
        // The message's rows left the platform's table; the connection's stay there.
        self::assertSame([0, 2], [
            (int) $this->db->value('SELECT COUNT(*) FROM mail_connection_events WHERE trace_id = ?', [self::MSG]),
            (int) $this->db->value('SELECT COUNT(*) FROM mail_connection_events WHERE trace_id = ?', [self::CONN]),
        ]);

        // Posted again (mk-mail could not remove the segment): nothing new.
        $this->assertInternal(200, $this->post(['events' => self::example()]));
        self::assertSame([9, 0], [$this->heldBy($a), $this->heldBy($b)]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_connection_events WHERE trace_id = ?', [self::MSG]));

        // Addresses are never kept in clear.
        $raw = json_encode([$this->db->rows('SELECT * FROM mail_trace_events'), $this->db->rows('SELECT * FROM mail_connection_events')], JSON_THROW_ON_ERROR);
        foreach (['one@mail.example.com', 'nobody@mail.example.com', 'friend@example.net'] as $address) {
            self::assertStringNotContainsString($address, $raw);
        }
    }

    public function testAMessageToTwoTenantsIsInBothAndAnUnknownOneInNeither(): void
    {
        $a = $this->mailTenant('Trace A', 'mail.example.com', 'one');
        $b = $this->mailTenant('Trace B', 'other.example.com', 'two');
        $conn = 'tr_BCDEFGHIJKLMNOPQRSTUVWXYZ2';
        $both = "$conn.1";
        $nowhere = "$conn.2";
        $this->assertInternal(200, $this->post(['events' => [
            self::event($conn, 1, '2026-12-06T12:00:00Z', 'connected', ['remote_ip' => '192.0.2.20']),
            self::event($both, 1, '2026-12-06T12:00:01Z', 'mail_from', [], 'friend@example.net'),
            self::event($both, 2, '2026-12-06T12:00:02Z', 'rcpt', ['code' => 250], 'One@Mail.Example.com'),
            self::event($both, 3, '2026-12-06T12:00:03Z', 'rcpt', ['code' => 250], 'two@other.example.com'),
            self::event($nowhere, 1, '2026-12-06T12:00:05Z', 'mail_from', [], 'scanner@example.org'),
            self::event($nowhere, 2, '2026-12-06T12:00:06Z', 'rcpt', ['code' => 550], 'nobody@mail.example.com'),
            self::event($nowhere, 3, '2026-12-06T12:00:07Z', 'rejected', ['code' => 554]),
        ]]));
        // Its later events arrive in another batch: they follow to both tenants.
        $this->assertInternal(200, $this->post(['events' => [
            self::event($both, 4, '2026-12-06T12:00:04Z', 'accepted', ['code' => 250]),
        ]]));
        foreach ([$a, $b] as $t) {
            self::assertSame([3, 1, 0], [$this->heldBy($t, $both), $this->heldBy($t, $conn), $this->heldBy($t, $nowhere)], $t->name);
        }
        self::assertSame(3, (int) $this->db->value('SELECT COUNT(*) FROM mail_connection_events WHERE trace_id = ?', [$nowhere]), 'it reached no tenant: the platform keeps it');

        // Each tenant reads its own copy and only it.
        foreach ([$a, $b] as $t) {
            $secret = $this->key($t, [Scope::MAIL_TRACES_READ], 'Trace key')['secret'];
            $list = $this->http('GET', "/v1/tenants/{$t->publicId}/mail-traces", $secret);
            self::assertSame(200, $list->status, $list->body);
            // its 3 events and its connection's 1, as many as the detail lists (#708)
            self::assertSame([[$both, 'accepted', 4]], array_map(static fn (array $s): array => [$s['trace_id'], $s['outcome'], $s['events']], $list->data()['data']));
            self::assertSame(404, $this->http('GET', "/v1/tenants/{$t->publicId}/mail-traces/$nowhere", $secret)->status);
            // Neither learns who else got the message: the other tenant's recipient is not in its copy.
            $detail = $this->http('GET', "/v1/tenants/{$t->publicId}/mail-traces/$both", $secret);
            self::assertCount(4, $detail->data()['events']);
            $addresses = array_values(array_filter(array_column($detail->data()['events'], 'address')));
            self::assertSame($t->id === $a->id ? ['friend@example.net', 'one@mail.example.com'] : ['friend@example.net', 'two@other.example.com'], $addresses);
        }
        // A tenant's key does not reach the other's traces.
        $secretA = $this->key($a, Scope::ALL, 'All of A')['secret'];
        self::assertContains($this->http('GET', "/v1/tenants/{$b->publicId}/mail-traces", $secretA)->status, [403, 404]);
    }

    /** #1755: a forward's events are in the trace of the mailbox's tenant only, its outside address never kept in clear. */
    public function testAForwardIsInItsTenantsTraceOnly(): void
    {
        $a = $this->mailTenant('Trace A', 'mail.example.com', 'one');
        $b = $this->mailTenant('Trace B', 'other.example.com', 'two');
        $store = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$a->id]);
        $msg = 'tr_CDEFGHIJKLMNOPQRSTUVWXYZ23.1';
        $this->assertInternal(200, $this->post(['events' => [
            self::event($msg, 1, '2026-12-22T12:00:00Z', 'rcpt', ['code' => 250], 'one@mail.example.com'),
            self::event($msg, 2, '2026-12-22T12:00:00Z', 'rcpt', ['code' => 250], 'two@other.example.com'),
            self::event($msg, 1310720, '2026-12-22T12:00:01Z', 'forward_queued', ['domain' => 'in.example.net', 'size' => 10], 'Box@in.example.net', $store),
        ]]));
        // what became of it comes later, in batches of their own
        $r = $this->post(['events' => [
            self::event($msg, 1310721, '2026-12-22T12:00:02Z', 'forward_waiting', ['domain' => 'in.example.net', 'reason' => 'connect', 'attempts' => 1], tenant: $store),
            self::event($msg, 1310975, '2026-12-22T12:01:02Z', 'forward_failed', ['domain' => 'in.example.net', 'reason' => 'refused', 'code' => 550, 'attempts' => 2], tenant: $store),
        ]]);
        self::assertSame(['accepted' => 2, 'skipped' => 0], $r->data());
        self::assertSame([4, 1], [$this->heldBy($a, $msg), $this->heldBy($b, $msg)]);
        self::assertStringNotContainsStringIgnoringCase('box@in.example.net', json_encode($this->db->rows('SELECT * FROM mail_trace_events'), JSON_THROW_ON_ERROR));
        $got = $this->http('GET', "/v1/tenants/{$a->publicId}/mail-traces/$msg", $this->key($a, [Scope::MAIL_TRACES_READ], 'Trace key')['secret']);
        $this->assertMatchesResponseSchema('mail_traces.get', 200, $got->data());
        self::assertSame(
            [['rcpt', 'one@mail.example.com'], ['forward_queued', 'box@in.example.net'], ['forward_waiting', null], ['forward_failed', null]],
            array_map(static fn (array $e): array => [$e['event'], $e['address']], $got->data()['events']),
        );
    }

    public function testStoredEventsNameTheMailboxByItsPublicId(): void
    {
        $a = $this->mailTenant('Trace A', 'mail.example.com', 'one');
        $mailbox = $this->db->row('SELECT public_id, store_id FROM mailboxes WHERE tenant_id = ?', [$a->id]) ?? self::fail('no mailbox');
        $store = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$a->id]);
        $conn = 'tr_CDEFGHIJKLMNOPQRSTUVWXYZ23';
        $this->assertInternal(200, $this->post(['events' => [
            self::event("$conn.1", 1048577, '2026-12-06T12:00:00Z', 'quarantined', ['mailbox' => $mailbox['store_id'], 'blob' => 'q1', 'blob_size' => 10], tenant: $store),
        ]]));
        $secret = $this->key($a, [Scope::MAIL_TRACES_READ], 'Trace key')['secret'];
        $got = $this->http('GET', "/v1/tenants/{$a->publicId}/mail-traces/$conn.1", $secret);
        self::assertSame(200, $got->status, $got->body);
        self::assertSame($mailbox['public_id'], $got->data()['events'][0]['data']['mailbox']);
        self::assertStringNotContainsString((string) $mailbox['store_id'], $got->body);
        self::assertStringNotContainsString($store, $got->body);
    }

    /**
     * A user's Junk and Not-junk actions (M6.2) go into the trace of a message their tenant holds, naming the mailbox
     * by its public id; one that names a message its tenant does not hold, or no tenant, is skipped, so a forged
     * trace id in a message cannot pull another tenant's trace. Under a connection's id they reach their tenant only.
     */
    public function testJunkActionsGoIntoTheirTenantsTraceOnly(): void
    {
        $a = $this->mailTenant('Trace A', 'mail.example.com', 'one');
        $b = $this->mailTenant('Trace B', 'other.example.com', 'two');
        $storeA = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$a->id]);
        $storeB = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$b->id]);
        $mailboxA = $this->db->row('SELECT public_id, store_id FROM mailboxes WHERE tenant_id = ?', [$a->id]) ?? self::fail('no mailbox');
        $mailboxB = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE tenant_id = ?', [$b->id]);
        $conn = 'tr_DEFGHIJKLMNOPQRSTUVWXYZ234';
        $msg = "$conn.1";
        $flag = static fn (string $trace, int $seq, string $event, string $tenant, string $mailbox): array => self::event($trace, $seq, '2026-12-08T04:00:00Z', $event,
            ['mailbox' => $mailbox, 'from' => 'inbox', 'to' => 'junk', 'via' => 'move', 'protocol' => 'imap'], tenant: $tenant);
        $this->assertInternal(200, $this->post(['events' => [
            self::event($msg, 1, '2026-12-08T03:59:00Z', 'rcpt', ['code' => 250], 'one@mail.example.com'),
            self::event($msg, 1048576, '2026-12-08T03:59:01Z', 'stored', ['mailbox' => $mailboxA['store_id'], 'folder' => 'f', 'verdict' => 'accept'], tenant: $storeA),
            $flag($msg, 4194304 + 2, 'flagged_spam', $storeA, (string) $mailboxA['store_id']), // in the same batch as its copy
        ]]));
        $r = $this->post(['events' => [
            $flag($msg, 4194304 + 4, 'flagged_ham', $storeA, (string) $mailboxA['store_id']),
            $flag($msg, 4194304 + 6, 'flagged_spam', $storeB, $mailboxB), // B does not hold it
            self::event($msg, 4194304 + 8, '2026-12-08T04:00:00Z', 'flagged_spam', ['via' => 'move']), // no tenant
            $flag('tr_EFGHIJKLMNOPQRSTUVWXYZ2345.1', 4194304, 'flagged_spam', $storeA, (string) $mailboxA['store_id']), // A holds no such message
            $flag('tr_FGHIJKLMNOPQRSTUVWXYZ23456', 1, 'flagged_spam', $storeB, $mailboxB), // a session's trace
        ]]);
        $this->assertInternal(200, $r);
        self::assertSame(['accepted' => 2, 'skipped' => 3], $r->data());
        self::assertSame([4, 0], [$this->heldBy($a, $msg), $this->heldBy($b, $msg)]);
        self::assertSame([0, 1], [$this->heldBy($a, 'tr_FGHIJKLMNOPQRSTUVWXYZ23456'), $this->heldBy($b, 'tr_FGHIJKLMNOPQRSTUVWXYZ23456')]);

        $secret = $this->key($a, [Scope::MAIL_TRACES_READ], 'Trace key')['secret'];
        $got = $this->http('GET', "/v1/tenants/{$a->publicId}/mail-traces/$msg", $secret);
        self::assertSame(200, $got->status, $got->body);
        $flags = array_values(array_filter($got->data()['events'], static fn (array $e): bool => str_starts_with((string) $e['event'], 'flagged_')));
        self::assertSame(['flagged_spam', 'flagged_ham'], array_column($flags, 'event'));
        self::assertSame($mailboxA['public_id'], $flags[0]['data']['mailbox']);
        self::assertStringNotContainsString($storeA, $got->body);
    }

    public function testABadEventIsSkippedAndABadBatchRefused(): void
    {
        $this->mailTenant('Trace A', 'mail.example.com', 'one');
        $good = self::event(self::CONN, 1, '2026-12-06T12:00:00Z', 'helo', ['name' => 'client.example.net']);
        $bad = [
            ['trace_id' => self::CONN, 'seq' => 2, 'at' => '2026-12-06T12:00:00Z', 'event' => 'teleported', 'data' => (object) []],
            ['trace_id' => 'tr_lowercase', 'seq' => 2, 'at' => '2026-12-06T12:00:00Z', 'event' => 'helo', 'data' => (object) []],
            ['trace_id' => self::CONN, 'seq' => 0, 'at' => '2026-12-06T12:00:00Z', 'event' => 'helo', 'data' => (object) []],
            ['trace_id' => self::CONN, 'seq' => 2, 'at' => 'yesterday', 'event' => 'helo', 'data' => (object) []],
            ['trace_id' => self::CONN, 'seq' => 2, 'at' => '1999-12-31T23:59:59Z', 'event' => 'helo', 'data' => (object) []],
            ['trace_id' => self::CONN, 'seq' => 2, 'at' => '2026-12-06T12:00:00Z', 'event' => 'helo', 'data' => [1, 2]],
            ['trace_id' => self::CONN, 'seq' => 2, 'at' => '2026-12-06T12:00:00Z', 'event' => 'helo', 'data' => (object) [], 'extra' => 1],
            ['trace_id' => self::CONN, 'seq' => 2, 'at' => '2026-12-06T12:00:00Z', 'event' => 'rcpt', 'address' => 'a b@example.com', 'data' => (object) []],
            ['trace_id' => self::CONN, 'seq' => 2, 'at' => '2026-12-06T12:00:00Z', 'event' => 'helo', 'data' => (object) ['x' => str_repeat('a', MailTrace::MAX_DATA)]],
        ];
        $mixed = $this->post(['events' => [$good, ...$bad]]);
        $this->assertInternal(200, $mixed);
        self::assertSame(['accepted' => 1, 'skipped' => count($bad)], $mixed->data());

        $this->assertInternal(422, $this->post(['events' => []]));
        $this->assertInternal(422, $this->post(['events' => array_fill(0, MailTrace::MAX_EVENTS + 1, $good)]));
        $this->assertInternal(422, $this->post(['events' => [$good], 'more' => true]));
        $this->assertInternal(422, $this->post(['events' => ['not an object']]));
        $this->assertInternal(400, $this->post('{"events": ['));
        $this->assertInternal(415, $this->post(['events' => [$good]], ['Content-Type' => 'text/plain']));
        $this->assertInternal(413, $this->post('{"events": [' . str_repeat(' ', MailTrace::MAX_BODY) . ']}'));
        self::assertSame(401, $this->post(['events' => [$good]], token: null)->status);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mail_connection_events'));
    }

    /**
     * #1554: the connect-time checks' events keep their typed fields and drop a field they do not know; a name that
     * is too long is cut, not refused; an rdns event without a known result is skipped.
     */
    public function testTheConnectChecksKeepTheirTypedFields(): void
    {
        $long = str_repeat('a', 300) . '.example.net';
        $events = [
            self::event(self::CONN, 1, '2026-12-06T12:00:00Z', 'rdns', ['result' => 'pass', 'name' => $long, 'names_checked' => 9, 'ms' => 12, 'extra' => 'dropped']),
            self::event(self::CONN, 2, '2026-12-06T12:00:00Z', 'dnsbl', ['action' => 'reject', 'unknown' => 1, 'zones' => [
                ['zone' => 'bl.example.org', 'listed' => true, 'codes' => ['127.0.0.2', 5, str_repeat('1', 50)], 'ms' => 4, 'error' => null, 'more' => 'x'],
                ['zone' => 'sc.example.net', 'listed' => 'yes', 'codes' => 'none', 'ms' => -1, 'error' => str_repeat('e', 300)],
                'not a zone',
            ]]),
            self::event(self::CONN, 3, '2026-12-06T12:00:00Z', 'helo', ['name' => 'client.example.net', 'esmtp' => true, 'is_ip_literal' => false, 'fqdn' => true, 'our_name' => 'no', 'matches_rdns' => null]),
            self::event(self::CONN, 4, '2026-12-06T12:00:00Z', 'rdns', ['result' => 'maybe']),
            self::event(self::CONN, 5, '2026-12-06T12:00:00Z', 'dnsbl', ['action' => 'none', 'zones' => 'none']),
        ];
        $r = $this->post(['events' => $events]);
        $this->assertInternal(200, $r);
        self::assertSame(['accepted' => 3, 'skipped' => 2], $r->data());
        $db = $this->db;
        $data = static fn (int $seq): array => json_decode((string) $db->value('SELECT data FROM mail_connection_events WHERE trace_id = ? AND seq = ?', [self::CONN, $seq]), true, 8, JSON_THROW_ON_ERROR);

        self::assertSame(['result' => 'pass', 'name' => substr($long, 0, 253), 'names_checked' => 3, 'ms' => 12], $data(1));
        self::assertSame(['zones' => [
            ['zone' => 'bl.example.org', 'listed' => true, 'codes' => ['127.0.0.2'], 'ms' => 4, 'error' => null],
            ['zone' => 'sc.example.net', 'listed' => false, 'codes' => [], 'ms' => 0, 'error' => str_repeat('e', 200)],
        ], 'action' => 'reject'], $data(2));
        self::assertSame(['name' => 'client.example.net', 'esmtp' => true, 'is_ip_literal' => false, 'fqdn' => true, 'matches_rdns' => null], $data(3));
    }

    /** @return array{Tenant, string} a tenant with three message traces, and its reading key */
    private function threeTraces(): array
    {
        $a = $this->mailTenant('Trace A', 'mail.example.com', 'one');
        $conn = 'tr_DEFGHIJKLMNOPQRSTUVWXYZ234';
        $events = [];
        foreach ([1 => ['tag', 'alpha@example.net', 'id-1@example.net'], 2 => ['quarantine', 'beta@example.net', 'id-2@example.net'], 3 => [null, 'alpha@example.net', 'id-3@example.net']] as $n => [$outcome, $from, $mid]) {
            $t = "$conn.$n";
            $at = "2026-12-06T12:0$n:00";
            $events[] = self::event($t, 1, "$at.000001Z", 'mail_from', [], $from);
            $events[] = self::event($t, 2, "$at.1Z", 'rcpt', ['code' => 250], 'one@mail.example.com');
            $events[] = self::event($t, 3, "$at.2Z", 'spam_verdict', ['outcome' => $outcome ?? 'accept', 'message_id' => $mid]);
            $events[] = self::event($t, 4, "$at.3Z", 'accepted', ['code' => 250]);
        }
        $this->assertInternal(200, $this->post(['events' => $events]));
        return [$a, $this->key($a, [Scope::MAIL_TRACES_READ], 'Trace key')['secret']];
    }

    public function testSearchFiltersAndPages(): void
    {
        [$a, $secret] = $this->threeTraces();
        $base = "/v1/tenants/{$a->publicId}/mail-traces";
        $conn = 'tr_DEFGHIJKLMNOPQRSTUVWXYZ234';
        $ids = fn (array $query): array => array_column($this->http('GET', $base, $secret, query: $query)->data()['data'], 'trace_id');

        $all = $this->http('GET', $base, $secret);
        $this->assertMatchesResponseSchema('mail_traces.search', 200, $all->data());
        self::assertSame(["$conn.3", "$conn.2", "$conn.1"], array_column($all->data()['data'], 'trace_id'), 'newest first');
        self::assertSame(['accepted', 'quarantine', 'tag'], array_column($all->data()['data'], 'outcome'));
        self::assertSame(['2026-12-06T12:03:00.000001Z', '2026-12-06T12:03:00.300000Z', 4], [$all->data()['data'][0]['first_at'], $all->data()['data'][0]['last_at'], $all->data()['data'][0]['events']]);

        self::assertSame(["$conn.3", "$conn.1"], $ids(['sender' => 'Alpha@Example.NET']), 'by the whole address, any case');
        self::assertSame([], $ids(['sender' => 'alpha@example']), 'never part of an address');
        self::assertSame(["$conn.3", "$conn.2", "$conn.1"], $ids(['recipient' => 'one@mail.example.com']));
        self::assertSame([], $ids(['recipient' => 'alpha@example.net']), 'a sender is not a recipient');
        self::assertSame(["$conn.2"], $ids(['message_id' => 'id-2@example.net']));
        self::assertSame(["$conn.2"], $ids(['outcome' => 'quarantine']));
        self::assertSame(["$conn.3", "$conn.2", "$conn.1"], $ids(['outcome' => 'accepted']));
        self::assertSame(["$conn.3", "$conn.2"], $ids(['since' => '2026-12-06T12:02:00Z']));
        self::assertSame(["$conn.1"], $ids(['until' => '2026-12-06T13:02:00+01:00']));
        self::assertSame(["$conn.1"], $ids(['sender' => 'alpha@example.net', 'until' => '2026-12-06T12:02:00Z']));

        // Pages of one, to the end.
        $seen = [];
        $cursor = null;
        do {
            $page = $this->http('GET', $base, $secret, query: ['limit' => '1'] + ($cursor === null ? [] : ['cursor' => $cursor]));
            self::assertSame(200, $page->status, $page->body);
            $seen = [...$seen, ...array_column($page->data()['data'], 'trace_id')];
            $cursor = $page->data()['next_cursor'];
        } while ($cursor !== null && count($seen) < 10);
        self::assertSame(["$conn.3", "$conn.2", "$conn.1"], $seen);

        foreach ([['outcome' => 'lost'], ['limit' => '0'], ['limit' => '101'], ['cursor' => 'abc'], ['since' => 'today'], ['recipient' => 'no-at-sign'], ['message_id' => "a b"]] as $query) {
            $refused = $this->http('GET', $base, $secret, query: $query);
            self::assertSame(422, $refused->status, json_encode($query) . ' ' . $refused->body);
            $this->assertMatchesResponseSchema('mail_traces.search', 422, $refused->data());
        }
    }

    /** M5.4: each search row says who and what: the sender, this tenant's recipients, the Message-ID and the score. */
    public function testSearchRowsNameTheSenderTheTenantsOwnRecipientsAndTheScore(): void
    {
        $a = $this->mailTenant('Trace A', 'mail.example.com', 'one');
        $this->services->mailDirectory()->addMailbox($a, 'sales@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        $b = $this->mailTenant('Trace B', 'other.example.com', 'two');
        $conn = 'tr_EFGHIJKLMNOPQRSTUVWXYZ2345';
        $events = [
            self::event("$conn.1", 1, '2026-12-06T12:00:01Z', 'mail_from', [], 'Friend@Example.net'),
            self::event("$conn.1", 2, '2026-12-06T12:00:02Z', 'rcpt', ['code' => 250], 'one@mail.example.com'),
            self::event("$conn.1", 3, '2026-12-06T12:00:02.5Z', 'rcpt', ['code' => 550, 'reason' => 'no such user'], 'nobody@mail.example.com'),
            self::event("$conn.1", 4, '2026-12-06T12:00:03Z', 'rcpt', ['code' => 250], 'sales@mail.example.com'),
            self::event("$conn.1", 5, '2026-12-06T12:00:03.5Z', 'rcpt', ['code' => 250], 'two@other.example.com'),
            self::event("$conn.1", 6, '2026-12-06T12:00:04Z', 'spam_verdict', ['score' => '2.5', 'rules' => [['rule' => 'MISSING_DATE', 'score' => '2.5']], 'outcome' => 'accept', 'message_id' => 'note-1@example.net']),
            self::event("$conn.1", 7, '2026-12-06T12:00:05Z', 'accepted', ['code' => 250]),
            // the null sender, no verdict
            self::event("$conn.2", 1, '2026-12-06T12:01:00Z', 'mail_from', ['null' => true]),
            self::event("$conn.2", 2, '2026-12-06T12:01:01Z', 'rcpt', ['code' => 250], 'one@mail.example.com'),
        ];
        $this->assertInternal(200, $this->post(['events' => $events]));

        $rows = $this->http('GET', "/v1/tenants/{$a->publicId}/mail-traces", $this->key($a, [Scope::MAIL_TRACES_READ], 'Trace key')['secret'])->data();
        $this->assertMatchesResponseSchema('mail_traces.search', 200, $rows);
        $pick = static fn (array $r): array => [$r['trace_id'], $r['sender'], $r['recipients'], $r['recipient_count'], $r['message_id'], $r['score']];
        self::assertSame([
            ["$conn.2", null, ['one@mail.example.com'], 1, null, null],
            ["$conn.1", 'friend@example.net', ['one@mail.example.com', 'sales@mail.example.com'], 2, 'note-1@example.net', '2.5'],
        ], array_map($pick, $rows['data']), 'a refused recipient is not counted; the other tenant\'s is not there');
        $theirs = $this->http('GET', "/v1/tenants/{$b->publicId}/mail-traces", $this->key($b, [Scope::MAIL_TRACES_READ], 'Trace key')['secret'])->data();
        self::assertSame([["$conn.1", 'friend@example.net', ['two@other.example.com'], 1, 'note-1@example.net', '2.5']], array_map($pick, $theirs['data']));

        // at most ten recipients named; the count says how many
        $many = 'tr_FGHIJKLMNOPQRSTUVWXYZ23456';
        $more = [self::event("$many.1", 1, '2026-12-06T12:05:00Z', 'mail_from', [], 'list@example.net')];
        for ($i = 1; $i <= 12; $i++) {
            $this->services->mailDirectory()->addMailbox($a, "m$i@mail.example.com", 'mailkern-mailbox-password', Actor::system());
            $more[] = self::event("$many.1", $i + 1, '2026-12-06T12:05:0' . min(9, $i) . 'Z', 'rcpt', ['code' => 250], "m$i@mail.example.com");
        }
        $this->assertInternal(200, $this->post(['events' => $more]));
        $top = $this->http('GET', "/v1/tenants/{$a->publicId}/mail-traces", $this->key($a, [Scope::MAIL_TRACES_READ], 'Trace key 2')['secret'], query: ['sender' => 'list@example.net'])->data()['data'][0];
        self::assertSame([MailTrace::SUMMARY_RECIPIENTS, 12], [count($top['recipients']), $top['recipient_count']]);
    }

    /** M1.11 part 2: a message to tenants with different spam policies has each tenant's own outcome, from its copy. */
    public function testWithMixedPoliciesEachTenantSeesItsOwnOutcome(): void
    {
        $a = $this->mailTenant('Trace A', 'mail.example.com', 'one');
        $b = $this->mailTenant('Trace B', 'other.example.com', 'two');
        $store = fn ($t, string $address): string => (string) $this->db->value('SELECT store_id FROM mailboxes WHERE tenant_id = ? AND address = ?', [$t->id, $address]);
        $m = 'tr_HIJKLMNOPQRSTUVWXYZ2345672.1';
        $this->assertInternal(200, $this->post(['events' => [
            self::event($m, 1, '2026-12-06T12:00:01Z', 'mail_from', [], 'friend@example.net'),
            self::event($m, 2, '2026-12-06T12:00:02Z', 'rcpt', ['code' => 250], 'one@mail.example.com'),
            self::event($m, 3, '2026-12-06T12:00:03Z', 'rcpt', ['code' => 250], 'two@other.example.com'),
            self::event($m, 4, '2026-12-06T12:00:04Z', 'spam_verdict', ['score' => '6.0', 'rules' => [], 'outcome' => 'quarantine', 'mixed_policies' => true]),
            self::event($m, 5, '2026-12-06T12:00:05Z', 'accepted', ['code' => 250]),
            self::event($m, 1048577, '2026-12-06T12:00:06Z', 'stored', ['mailbox' => $store($a, 'one@mail.example.com'), 'folder' => 'Junk', 'verdict' => 'tag'], tenant: (string) $a->publicId),
            self::event($m, 1048578, '2026-12-06T12:00:07Z', 'quarantined', ['mailbox' => $store($b, 'two@other.example.com'), 'verdict' => 'quarantine'], tenant: (string) $b->publicId),
        ]]));
        $outcome = fn ($t): ?string => $this->http('GET', "/v1/tenants/{$t->publicId}/mail-traces", $this->key($t, [Scope::MAIL_TRACES_READ], 'Trace key')['secret'])->data()['data'][0]['outcome'] ?? 'none';
        self::assertSame(['tag', 'quarantine'], [$outcome($a), $outcome($b)]);
    }

    /**
     * docs/VIRUS-SCANNING.md section 8: a message refused for a virus at the end of DATA reached its tenants, so each
     * has the virus_verdict event in its trace; a copy held for a virus says why, and quarantine is its outcome.
     */
    public function testAVirusVerdictReachesEachTenant(): void
    {
        $a = $this->mailTenant('Trace A', 'mail.example.com', 'one');
        $b = $this->mailTenant('Trace B', 'other.example.com', 'two');
        $m = 'tr_HIJKLMNOPQRSTUVWXYZ2345672';
        $scan = ['scanner' => 'clamav', 'engine' => 'clamav 1.5.5', 'signatures' => '28196', 'result' => 'infected', 'names' => ['Test.Marker'], 'bytes' => 412, 'took_ms' => 23, 'direction' => 'inbound'];
        $start = static fn (string $trace): array => [
            self::event($trace, 1, '2026-12-06T12:00:01Z', 'mail_from', [], 'friend@example.net'),
            self::event($trace, 2, '2026-12-06T12:00:02Z', 'rcpt', ['code' => 250], 'one@mail.example.com'),
            self::event($trace, 3, '2026-12-06T12:00:03Z', 'rcpt', ['code' => 250], 'two@other.example.com'),
        ];
        $this->assertInternal(200, $this->post(['events' => [
            ...$start("$m.1"),
            self::event("$m.1", 4, '2026-12-06T12:00:04Z', 'virus_verdict', $scan + ['outcome' => 'reject']),
            self::event("$m.1", 5, '2026-12-06T12:00:05Z', 'rejected', ['code' => 550, 'status' => '5.7.1', 'reason' => 'Message refused: it contains a virus (Test.Marker)']),
            ...$start("$m.2"),
            self::event("$m.2", 4, '2026-12-06T12:00:04Z', 'virus_verdict', $scan + ['outcome' => 'quarantine', 'mixed_policies' => true]),
            self::event("$m.2", 5, '2026-12-06T12:00:05Z', 'spam_verdict', ['score' => '0.0', 'rules' => [], 'outcome' => 'accept']),
            self::event("$m.2", 6, '2026-12-06T12:00:06Z', 'accepted', ['code' => 250]),
            self::event("$m.2", 1048577, '2026-12-06T12:00:07Z', 'quarantined', ['verdict' => 'quarantine', 'reason' => 'virus', 'names' => ['Test.Marker']], tenant: (string) $a->publicId),
        ]]));
        foreach ([$a, $b] as $tenant) {
            $secret = $this->key($tenant, [Scope::MAIL_TRACES_READ], 'Trace key')['secret'];
            $got = $this->http('GET', "/v1/tenants/{$tenant->publicId}/mail-traces/$m.1", $secret);
            self::assertSame(200, $got->status, $got->body);
            $this->assertMatchesResponseSchema('mail_traces.get', 200, $got->body);
            $events = array_column($got->data()['events'], 'data', 'event');
            self::assertSame(['infected', ['Test.Marker'], 'reject'], [$events['virus_verdict']['result'] ?? null, $events['virus_verdict']['names'] ?? null, $events['virus_verdict']['outcome'] ?? null]);
            self::assertArrayHasKey('rejected', $events);
        }
        $secret = $this->key($a, [Scope::MAIL_TRACES_READ], 'Trace key 2')['secret'];
        $held = $this->http('GET', "/v1/tenants/{$a->publicId}/mail-traces/$m.2", $secret)->data();
        $events = array_column($held['events'], 'data', 'event');
        self::assertSame(['virus', ['Test.Marker']], [$events['quarantined']['reason'] ?? null, $events['quarantined']['names'] ?? null]);
        $outcomes = array_column($this->http('GET', "/v1/tenants/{$a->publicId}/mail-traces", $secret)->data()['data'], 'outcome', 'trace_id');
        self::assertSame(['rejected', 'quarantine'], [$outcomes["$m.1"] ?? null, $outcomes["$m.2"] ?? null]);
    }

    /**
     * docs/VIRUS-SCANNING.md section 2.2 (V4): a sent message refused for a virus is in the sender's tenant's trace, and
     * counted on the sending mailbox's send usage for 30 days, with its trace. A clean scan, an older one, one received
     * and another mailbox's are not counted.
     */
    public function testASentVirusIsCountedOnItsMailbox(): void
    {
        $a = $this->mailTenant('Sender A', 'mail.example.com', 'one');
        $b = $this->mailTenant('Sender B', 'other.example.com', 'two');
        $this->clock->set(new \DateTimeImmutable('2026-12-10 12:00:00', new \DateTimeZone('UTC')));
        $m = 'tr_MNOPQRSTUVWXYZ234567ABCDEF';
        $scan = ['scanner' => 'clamav', 'engine' => 'clamav 1.5.5', 'signatures' => '28196', 'bytes' => 412, 'took_ms' => 23, 'direction' => 'outbound'];
        $infected = $scan + ['result' => 'infected', 'names' => ['Test.Marker', 'Test.Other'], 'outcome' => 'reject'];
        $sent = fn (string $trace, string $at, array $verdict, Tenant $t, string $address): array => [
            self::event($trace, 1, $at, 'mail_from', [], $address),
            self::event($trace, 2, $at, 'submitted', ['size' => 412, 'recipients' => 0, 'outbound_recipients' => 1], $address, (string) $t->publicId),
            self::event($trace, 3, $at, 'virus_verdict', $verdict, $address, (string) $t->publicId),
            self::event($trace, 4, $at, 'rejected', ['code' => 554, 'status' => '5.7.1', 'reason' => 'Message not sent: it contains a virus (Test.Marker)']),
        ];
        $this->assertInternal(200, $this->post(['events' => [
            ...$sent("$m.1", '2026-12-06T12:00:01Z', $infected, $a, 'one@mail.example.com'),
            ...$sent("$m.2", '2026-12-07T12:00:01Z', $scan + ['result' => 'clean', 'outcome' => 'accept'], $a, 'one@mail.example.com'),
            ...$sent("$m.3", '2026-11-01T12:00:01Z', $infected, $a, 'one@mail.example.com'),
            ...$sent("$m.4", '2026-12-08T12:00:01Z', $infected, $b, 'two@other.example.com'),
            ...$sent("$m.5", '2026-12-09T12:00:01Z', $infected, $a, 'One@Mail.Example.com'),
            // received: the event names no mailbox
            self::event("$m.6", 1, '2026-12-09T13:00:01Z', 'rcpt', ['code' => 250], 'one@mail.example.com'),
            self::event("$m.6", 2, '2026-12-09T13:00:02Z', 'virus_verdict', ['direction' => 'inbound'] + $infected),
        ]]));
        $secret = $this->key($a, Scope::ALL, 'Mailbox key')['secret'];
        $trace = $this->http('GET', "/v1/tenants/{$a->publicId}/mail-traces/$m.1", $secret)->data();
        self::assertSame(['mail_from', 'submitted', 'virus_verdict', 'rejected'], array_column($trace['events'], 'event'));
        $mailbox = $this->services->mailDirectory()->mailbox('one@mail.example.com') ?? self::fail('no mailbox');
        $usage = $this->http('GET', "/v1/tenants/{$a->publicId}/mailboxes/{$mailbox->publicId}/send-usage", $secret);
        self::assertSame(200, $usage->status, $usage->body);
        $this->assertMatchesResponseSchema('mailboxes.send_usage', 200, $usage->data());
        self::assertSame(['days' => 30, 'count' => 2, 'messages' => [
            ['trace_id' => "$m.5", 'at' => '2026-12-09T12:00:01.000000Z', 'names' => ['Test.Marker', 'Test.Other']],
            ['trace_id' => "$m.1", 'at' => '2026-12-06T12:00:01.000000Z', 'names' => ['Test.Marker', 'Test.Other']],
        ]], $usage->data()['virus_outbound']);
        $other = $this->services->mailDirectory()->mailbox('two@other.example.com') ?? self::fail('no mailbox');
        $theirs = $this->http('GET', "/v1/tenants/{$b->publicId}/mailboxes/{$other->publicId}/send-usage", $this->key($b, Scope::ALL, 'B key')['secret'])->data();
        self::assertSame([1, "$m.4"], [$theirs['virus_outbound']['count'], $theirs['virus_outbound']['messages'][0]['trace_id'] ?? null]);
        // 30 days on, the first is no longer counted
        $this->clock->set(new \DateTimeImmutable('2027-01-06 12:00:02', new \DateTimeZone('UTC')));
        self::assertSame(1, $this->http('GET', "/v1/tenants/{$a->publicId}/mailboxes/{$mailbox->publicId}/send-usage", $secret)->data()['virus_outbound']['count']);
    }

    public function testDetailHasTheConnectionAndTheAddresses(): void
    {
        [$a, $secret] = $this->threeTraces();
        $conn = 'tr_DEFGHIJKLMNOPQRSTUVWXYZ234';
        $this->assertInternal(200, $this->post(['events' => [self::event($conn, 1, '2026-12-06T12:00:59Z', 'connected', ['remote_ip' => '192.0.2.30'])]]));
        $got = $this->http('GET', "/v1/tenants/{$a->publicId}/mail-traces/$conn.2", $secret);
        self::assertSame(200, $got->status, $got->body);
        $this->assertMatchesResponseSchema('mail_traces.get', 200, $got->body);
        self::assertSame(["$conn.2", $conn], [$got->data()['trace_id'], $got->data()['connection_trace_id']]);
        self::assertSame(
            [['connected', null], ['mail_from', 'beta@example.net'], ['rcpt', 'one@mail.example.com'], ['spam_verdict', null], ['accepted', null]],
            array_map(static fn (array $e): array => [$e['event'], $e['address']], $got->data()['events']),
        );
        self::assertSame('192.0.2.30', $got->data()['events'][0]['data']['remote_ip']);
        // The connection's own id is not a message trace; unknown and malformed ids are not found.
        foreach (["$conn.9", 'tr_ZZZZZZZZZZZZZZZZZZZZZZZZZZ.1', 'nonsense'] as $missing) {
            $nf = $this->http('GET', "/v1/tenants/{$a->publicId}/mail-traces/$missing", $secret);
            self::assertSame(404, $nf->status, $missing);
            $this->assertMatchesResponseSchema('mail_traces.get', 404, $nf->data());
        }
    }

    public function testTheTenantsPeopleAndKeysWithTheScopeReadIt(): void
    {
        [$a] = $this->threeTraces();
        $base = "/v1/tenants/{$a->publicId}/mail-traces";
        $other = $this->http('GET', $base, $this->key($a, [Scope::MAILBOXES_READ], 'Mailbox key')['secret']);
        self::assertSame(403, $other->status, $other->body);
        $this->assertMatchesResponseSchema('mail_traces.search', 403, $other->data());
        // #873: members and viewers read the traces too, read only
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($a, $role, "$role@trace.example"));
            $list = $this->httpAs($session, 'GET', $base);
            self::assertSame(200, $list->status, $role);
            $trace = (string) $list->data()['data'][0]['trace_id'];
            self::assertSame(200, $this->httpAs($session, 'GET', "$base/" . rawurlencode($trace))->status, $role);
        }
        $owner = $this->signIn($this->member($a, 'owner', 'owner@trace.example'));
        self::assertSame(200, $this->httpAs($owner, 'GET', $base)->status);
        self::assertNotContains(Scope::MAIL_TRACES_READ, Scope::DEFAULT);
    }

    public function testTheToolsOverMcpReadOnly(): void
    {
        [$a] = $this->threeTraces();
        $actor = $this->key($a, Scope::ALL, 'Trace key')['actor'];
        $tools = json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list'], $actor), JSON_THROW_ON_ERROR), true)['result']['tools'];
        $names = array_values(array_filter(array_column($tools, 'name'), static fn (string $n): bool => str_starts_with($n, 'mail_traces_')));
        sort($names);
        self::assertSame(['mail_traces_get', 'mail_traces_search'], $names, 'read-only: nothing edits or deletes a trace');
        $call = function (string $name, array $arguments) use ($actor): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $actor);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $found = $call('mail_traces_search', ['tenant' => $a->publicId, 'outcome' => 'tag']);
        self::assertFalse($found['isError'] ?? false, json_encode($found));
        $id = $found['structuredContent']['data'][0]['trace_id'];
        self::assertSame(4, count($call('mail_traces_get', ['tenant' => $a->publicId, 'trace' => $id])['structuredContent']['events']));
        foreach ($this->services->openApi()->operations() as $op) {
            if (str_contains($op->path, '/mail-traces')) {
                self::assertSame('GET', $op->method, "$op->id writes to the trace");
            }
        }
    }

    /**
     * #1551: the platform's own trace (mail_connection_events), for operators: each connection with what reached no
     * tenant, newest first, found by an address, and one connection's events in order with their addresses. A tenant's
     * key, owner and member are refused, over HTTP and MCP; a message that reached a tenant is not here.
     */
    public function testOperatorsReadThePlatformsTraceAndNobodyElse(): void
    {
        $a = $this->mailTenant('Trace A', 'mail.example.com', 'one');
        $conn = 'tr_FGHIJKLMNOPQRSTUVWXYZ2345A';
        $other = 'tr_GHIJKLMNOPQRSTUVWXYZ2345AB';
        $this->assertInternal(200, $this->post(['events' => [
            self::event($conn, 1, '2026-12-06T12:00:00Z', 'connected', ['remote_ip' => '192.0.2.40']),
            self::event($conn, 2, '2026-12-06T12:00:00Z', 'rdns', ['result' => 'none', 'name' => '', 'names_checked' => 0, 'ms' => 4]),
            // reached tenant A: its rows leave the platform's table
            self::event("$conn.1", 1, '2026-12-06T12:00:01Z', 'mail_from', [], 'friend@example.net'),
            self::event("$conn.1", 2, '2026-12-06T12:00:02Z', 'rcpt', ['code' => 250], 'one@mail.example.com'),
            // reached nobody: it stays
            self::event("$conn.2", 1, '2026-12-06T12:00:03Z', 'mail_from', [], 'scanner@example.org'),
            self::event("$conn.2", 2, '2026-12-06T12:00:04Z', 'rcpt', ['code' => 550], 'nobody@mail.example.com'),
            self::event("$conn.2", 3, '2026-12-06T12:00:05Z', 'rejected', ['code' => 554]),
            self::event($other, 1, '2026-12-06T13:00:00Z', 'connected', ['remote_ip' => '192.0.2.41']),
        ]]));
        $op = $this->operatorSession();

        $list = $this->httpAs($op, 'GET', '/v1/platform/mail-traces');
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('platform_mail_traces.search', 200, $list->body);
        self::assertSame(
            [[$other, 1, 0, false, '192.0.2.41'], [$conn, 5, 1, true, '192.0.2.40']],
            array_map(static fn (array $s): array => [$s['trace_id'], $s['events'], $s['messages'], $s['rejected'], $s['remote_ip']], $list->data()['data']),
        );
        // By an address (case does not matter); one the platform's rows do not name finds nothing.
        $found = $this->httpAs($op, 'GET', '/v1/platform/mail-traces', query: ['address' => 'Scanner@Example.org']);
        self::assertSame([$conn], array_column($found->data()['data'], 'trace_id'));
        self::assertSame([], $this->httpAs($op, 'GET', '/v1/platform/mail-traces', query: ['address' => 'one@mail.example.com'])->data()['data']);
        self::assertSame([$conn], array_column($this->httpAs($op, 'GET', '/v1/platform/mail-traces', query: ['until' => '2026-12-06T12:30:00Z'])->data()['data'], 'trace_id'));
        // Pages: one at a time, the cursor goes on.
        $first = $this->httpAs($op, 'GET', '/v1/platform/mail-traces', query: ['limit' => '1'])->data();
        self::assertNotNull($first['next_cursor']);
        $second = $this->httpAs($op, 'GET', '/v1/platform/mail-traces', query: ['limit' => '1', 'cursor' => $first['next_cursor']])->data();
        self::assertSame([[$other], [$conn], null], [array_column($first['data'], 'trace_id'), array_column($second['data'], 'trace_id'), $second['next_cursor']]);
        self::assertSame(422, $this->httpAs($op, 'GET', '/v1/platform/mail-traces', query: ['address' => 'not an address'])->status);
        self::assertSame(422, $this->httpAs($op, 'GET', '/v1/platform/mail-traces', query: ['cursor' => 'nonsense'])->status);

        // One connection, from its own id or a message's: the events in order, addresses decrypted.
        foreach ([$conn, "$conn.2"] as $id) {
            $got = $this->httpAs($op, 'GET', "/v1/platform/mail-traces/$id");
            self::assertSame(200, $got->status, $got->body);
            $this->assertMatchesResponseSchema('platform_mail_traces.get', 200, $got->body);
            self::assertSame($conn, $got->data()['trace_id']);
            self::assertSame(
                [['connected', null], ['rdns', null], ['mail_from', 'scanner@example.org'], ['rcpt', 'nobody@mail.example.com'], ['rejected', null]],
                array_map(static fn (array $e): array => [$e['event'], $e['address']], $got->data()['events']),
            );
        }
        foreach (['tr_ZZZZZZZZZZZZZZZZZZZZZZZZZZ', 'nonsense'] as $missing) {
            self::assertSame(404, $this->httpAs($op, 'GET', "/v1/platform/mail-traces/$missing")->status, $missing);
        }

        // Nobody else: a tenant's key with every scope, its owner and its member.
        $refused = [
            $this->http('GET', '/v1/platform/mail-traces', $this->key($a, Scope::ALL, 'All of A')['secret']),
            $this->http('GET', "/v1/platform/mail-traces/$conn", $this->key($a, Scope::ALL, 'All of A 2')['secret']),
        ];
        foreach (['owner', 'member'] as $role) {
            $session = $this->signIn($this->member($a, $role, "$role@platform-trace.example"));
            $refused[] = $this->httpAs($session, 'GET', '/v1/platform/mail-traces');
            $refused[] = $this->httpAs($session, 'GET', "/v1/platform/mail-traces/$conn");
        }
        foreach ($refused as $r) {
            self::assertSame(403, $r->status, $r->body);
            self::assertSame('operator_required', $r->data()['code']);
            self::assertStringNotContainsString('192.0.2.40', $r->body);
        }

        // MCP: an operator calls the tools; a tenant's key does not.
        $call = function (Actor $actor, string $name, array $arguments): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $actor);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $byOperator = $call($this->operatorActor(), 'platform_mail_traces_get', ['trace' => $conn]);
        self::assertFalse($byOperator['isError'] ?? false, json_encode($byOperator));
        self::assertCount(5, $byOperator['structuredContent']['events']);
        $byKey = $call($this->key($a, Scope::ALL, 'All of A 3')['actor'], 'platform_mail_traces_search', []);
        self::assertSame('operator_required', $byKey['structuredContent']['code'] ?? null, json_encode($byKey));
    }

    public function testRetentionPurgesTheTraceAfterTraceDaysAndThePlatformsAfterThirty(): void
    {
        [$a] = $this->threeTraces();
        $this->assertInternal(200, $this->post(['events' => [self::event('tr_EFGHIJKLMNOPQRSTUVWXYZ2345.1', 1, '2026-12-06T12:00:00Z', 'rcpt', ['code' => 550], 'nobody@mail.example.com')]]));
        $held = $this->heldBy($a);
        self::assertSame(12, $held);

        // 29 days later nothing goes; the floor holds whatever the setting.
        $this->clock->set(new \DateTimeImmutable('2027-01-04 12:00:00', new \DateTimeZone('UTC')));
        $this->services->retentionPurge()->run();
        self::assertSame(12, $this->heldBy($a));

        // A longer setting keeps them past 30 days.
        $this->services->tenantService()->update($this->operatorActor(), $a->publicId, $a->version, ['retention' => ['trace_days' => 60]]);
        $this->clock->set(new \DateTimeImmutable('2027-01-10 12:00:00', new \DateTimeZone('UTC')));
        $this->services->retentionPurge()->run();
        self::assertSame(12, $this->heldBy($a));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_connection_events'), 'the platform\'s go after 30 days');

        $this->clock->set(new \DateTimeImmutable('2027-02-05 12:00:00', new \DateTimeZone('UTC')));
        $counts = $this->services->retentionPurge()->run();
        self::assertSame(0, $this->heldBy($a));
        self::assertSame(12, $counts['trace_events'] ?? null);
        $record = $this->db->row("SELECT detail FROM audit_events WHERE tenant_id = ? AND action = 'tenant.retention_purged' ORDER BY id DESC LIMIT 1", [$a->id]) ?? self::fail('no purge record');
        $detail = json_decode((string) $record['detail'], true, 8, JSON_THROW_ON_ERROR);
        self::assertSame([12, 60], [$detail['trace_events'] ?? null, $detail['trace_days'] ?? null]);
    }
}
