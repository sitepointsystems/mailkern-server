<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\MailServer\MailTrace;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Ui\MailTracePages;

/**
 * The mail trace screens (M5.4): the Mail traces tab, the search and its errors, the list's rows, a trace's
 * timeline with the checks and the verdict's rules, who may see them, and another tenant's traces.
 */
final class MailTracePagesTest extends AppTestCase
{
    private const string CONN = 'tr_GHIJKLMNOPQRSTUVWXYZ234567';

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    /** @param array<string, mixed> $data @return array<string, mixed> */
    private static function event(string $trace, int $seq, string $at, string $event, array $data = [], string $address = '', string $tenant = ''): array
    {
        return array_filter(['trace_id' => $trace, 'seq' => $seq, 'at' => $at, 'event' => $event, 'tenant' => $tenant, 'address' => $address], static fn ($v): bool => $v !== '')
            + ['data' => (object) $data];
    }

    /** @param list<array<string, mixed>> $events */
    private function ingest(array $events): void
    {
        $decoded = json_decode((string) json_encode($events, JSON_UNESCAPED_SLASHES), false);
        self::assertIsArray($decoded);
        $result = $this->services->mailTrace()->ingest($decoded);
        self::assertSame(0, $result['skipped'], 'every fixture event is valid');
    }

    private function mailTenant(string $name, string $domain, string $local): Tenant
    {
        $tenant = $this->tenant($name);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, $domain, Actor::system());
        $directory->addMailbox($tenant, "$local@$domain", 'mailkern-mailbox-password', Actor::system(), 5_000_000, null, ['imap', 'smtp']);
        return $this->services->tenantRepository()->byId($tenant->id) ?? self::fail('no tenant');
    }

    /** One connection with two messages: .1 tagged and stored, with every check; .2 refused at DATA. */
    private function seed(Tenant $tenant): void
    {
        $store = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE tenant_id = ? AND address = ?', [$tenant->id, 'one@mail.example.com']);
        $c = self::CONN;
        $this->ingest([
            self::event($c, 1, '2026-12-06T12:00:00Z', 'connected', ['remote_ip' => '192.0.2.10', 'remote_port' => 40000, 'listener' => 'smtp', 'tls' => false]),
            self::event($c, 2, '2026-12-06T12:00:00.100Z', 'helo', ['name' => 'mx.example.net', 'esmtp' => true]),
            self::event($c, 3, '2026-12-06T12:00:00.200Z', 'tls', ['version' => 'TLS 1.3', 'cipher' => 'TLS_AES_128_GCM_SHA256', 'sni' => 'mx.mail.example.com']),
            self::event("$c.1", 1, '2026-12-06T12:00:01Z', 'mail_from', ['body' => '8BITMIME', 'declared_size' => 2048], 'friend@example.net'),
            self::event("$c.1", 2, '2026-12-06T12:00:01.100Z', 'spf', ['result' => 'pass', 'identity' => 'mailfrom', 'domain' => 'example.net', 'mechanism' => 'ip4:192.0.2.0/24', 'lookups' => 1, 'void_lookups' => 0]),
            self::event("$c.1", 3, '2026-12-06T12:00:01.200Z', 'rcpt', ['code' => 250, 'status' => '2.1.5'], 'one@mail.example.com'),
            self::event("$c.1", 4, '2026-12-06T12:00:01.300Z', 'rcpt', ['code' => 550, 'status' => '5.1.1', 'reason' => 'no such user'], 'nobody@mail.example.com'),
            self::event("$c.1", 5, '2026-12-06T12:00:02Z', 'data_received', ['size' => 2000]),
            self::event("$c.1", 6, '2026-12-06T12:00:02.100Z', 'dkim', ['signatures' => [['domain' => 'example.net', 'selector' => 's1', 'algorithm' => 'ed25519-sha256', 'result' => 'pass', 'reason' => '']]]),
            self::event("$c.1", 7, '2026-12-06T12:00:02.200Z', 'dmarc', ['results' => [['result' => 'pass', 'from_domain' => 'example.net', 'policy_domain' => 'example.net', 'org_domain' => 'example.net', 'policy' => 'reject', 'disposition' => 'none', 'spf_aligned' => true, 'dkim_aligned' => true, 'reason' => '']], 'lookups' => 1]),
            self::event("$c.1", 8, '2026-12-06T12:00:02.300Z', 'spam_verdict', ['score' => '6.5', 'rules' => [['rule' => 'MISSING_DATE', 'score' => '1.5'], ['rule' => 'BAYES_HIGH', 'score' => '5.0'], ['rule' => '<script>x</script>', 'score' => '0']], 'outcome' => 'tag', 'thresholds' => ['tag' => '5', 'quarantine' => '10', 'reject' => '15'], 'header_fields' => 9, 'defects' => ['missing Date'], 'message_id' => 'note-1@example.net']),
            self::event("$c.1", 9, '2026-12-06T12:00:02.400Z', 'accepted', ['code' => 250, 'status' => '2.0.0', 'reason' => "queued as $c.1"]),
            self::event("$c.1", 10, '2026-12-06T12:00:02.500Z', 'stored', ['mailbox' => $store, 'folder' => 'Junk', 'uid' => 7, 'blob_size' => 2100], tenant: (string) $tenant->publicId),
            self::event("$c.2", 1, '2026-12-06T12:00:05Z', 'mail_from', [], 'spammer@example.org'),
            self::event("$c.2", 2, '2026-12-06T12:00:05.100Z', 'rcpt', ['code' => 250], 'one@mail.example.com'),
            self::event("$c.2", 3, '2026-12-06T12:00:06Z', 'spam_verdict', ['score' => '20', 'rules' => [], 'outcome' => 'reject', 'thresholds' => ['tag' => '5', 'quarantine' => '10', 'reject' => '15']]),
            self::event("$c.2", 4, '2026-12-06T12:00:06.100Z', 'rejected', ['code' => 550, 'status' => '5.7.1', 'reason' => 'spam']),
        ]);
    }

    public function testAnOwnerSearchesTheTracesAndOpensOne(): void
    {
        $tenant = $this->mailTenant('Acme', 'mail.example.com', 'one');
        $this->seed($tenant);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/mail-traces";

        $list = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(['Mail traces'], $this->texts($list, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));
        self::assertSame([self::CONN . '.2', self::CONN . '.1'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($list->query('//tr/@data-row') ?: [])));
        $row = '//tr[@data-row="' . self::CONN . '.1"]';
        self::assertSame(['6 Dec 2026, 12:00:01'], $this->texts($list, "$row//*[@data-received]"));
        self::assertSame(['friend@example.net', 'one@mail.example.com', 'Tagged as spam', '6.5', '13'], $this->texts($list, "$row/td[position() > 1]"), 'the refused recipient is not listed; the connection\'s 3 events count too, as on its page (QA report 9)');
        self::assertSame(['From friend@example.net', 'To one@mail.example.com'], $this->texts($list, "$row//*[@data-folded]/p"), 'on a phone, under the time');
        self::assertSame("$base/" . self::CONN . '.1', $list->query("$row//a/@href")->item(0)?->nodeValue);
        self::assertSame(['Rejected', '20'], array_slice($this->texts($list, '//tr[@data-row="' . self::CONN . '.2"]/td'), 3, 2));

        // the filters, each through the API
        $found = fn (array $query): array => array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($this->dom($this->browser($owner, 'GET', $base, query: $query))->query('//tr/@data-row') ?: []));
        self::assertSame([self::CONN . '.1'], $found(['sender' => 'Friend@Example.net']));
        self::assertSame([self::CONN . '.2'], $found(['outcome' => 'rejected']));
        self::assertSame([self::CONN . '.1'], $found(['message_id' => '<note-1@example.net>']), 'the angle brackets are dropped');
        self::assertSame([self::CONN . '.2', self::CONN . '.1'], $found(['recipient' => 'one@mail.example.com', 'since' => '2026-12-06T11:59', 'until' => '2026-12-06T12:01']));
        self::assertSame([self::CONN . '.2'], $found(['since' => '2026-12-06T12:00:03']), 'seconds count');
        self::assertSame([], $found(['since' => '2026-12-06T12:01']));
        self::assertSame([self::CONN . '.1'], $found(['recipient' => 'nobody@mail.example.com']), 'a refused recipient finds the message that tried');
        $none = $this->dom($this->browser($owner, 'GET', $base, query: ['recipient' => 'else@mail.example.com']));
        self::assertSame(['No message matches.'], $this->texts($none, '//*[@data-empty]'));
        self::assertSame(1, $none->query('//*[@data-clear]')->length);

        // a search the API refuses says why, on the form, with what was typed
        $bad = $this->browser($owner, 'GET', $base, query: ['sender' => 'not-an-address', 'since' => 'yesterday']);
        self::assertSame(422, $bad->status);
        $badDom = $this->dom($bad);
        self::assertSame(['sender is an e-mail address.'], $this->texts($badDom, '//*[@data-error-for="sender"]'));
        self::assertStringContainsString('date and time', $this->texts($badDom, '//*[@data-error-for="since"]')[0] ?? '');
        self::assertSame('not-an-address', $badDom->query('//input[@name="sender"]/@value')->item(0)?->nodeValue);
        self::assertSame(0, $badDom->query('//table[@data-resource="mail_traces"]')->length);
        $outcome = $this->browser($owner, 'GET', $base, query: ['outcome' => 'lost']);
        self::assertSame(422, $outcome->status);
        $cursor = $this->browser($owner, 'GET', $base, query: ['cursor' => 'not-a-cursor']);
        self::assertSame([422, ['The cursor is not one this API returned.']], [$cursor->status, $this->texts($this->dom($cursor), '//*[@data-form-error]')]);

        // open a trace by its id
        $open = $this->browser($owner, 'GET', $base, query: ['trace' => ' ' . self::CONN . '.1 ']);
        self::assertSame([303, "$base/" . self::CONN . '.1'], [$open->status, $open->headers['Location'] ?? null]);
        $wrong = $this->browser($owner, 'GET', $base, query: ['trace' => 'tr_short']);
        self::assertSame(422, $wrong->status);
        self::assertStringContainsString('tr_ followed by 26', $this->texts($this->dom($wrong), '//*[@data-error-for="trace"]')[0] ?? '');

        // the trace's page
        $page = $this->dom($this->browser($owner, 'GET', "$base/" . self::CONN . '.1'));
        self::assertSame(['friend@example.net'], $this->texts($page, '//h1'));
        self::assertSame('tag', $page->query('//*[@data-outcome]/@data-outcome')->item(0)?->nodeValue);
        self::assertSame(['one@mail.example.com', 'nobody@mail.example.com Refused 550 no such user'], $this->texts($page, '//*[@data-envelope-recipients]/li'));
        self::assertSame(['250 2.0.0 queued as ' . self::CONN . '.1'], $this->texts($page, '//*[@data-reply]'));
        self::assertStringContainsString('192.0.2.10 on smtp', $this->texts($page, '//*[@data-connection]')[0] ?? '');
        $mailbox = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE tenant_id = ? AND address = ?', [$tenant->id, 'one@mail.example.com']);
        self::assertSame("/tenants/{$tenant->publicId}/mailboxes/$mailbox", $page->query('//*[@data-delivered]//a/@href')->item(0)?->nodeValue);
        self::assertStringContainsString('in Junk, 2,100 bytes', $this->texts($page, '//*[@data-delivered]')[0] ?? '');
        self::assertStringContainsString('PASS example.net', $this->texts($page, '//*[@data-check="spf"]')[0] ?? '');
        self::assertStringContainsString('PASS example.net s1, ed25519-sha256', $this->texts($page, '//*[@data-check="dkim"]')[0] ?? '');
        self::assertStringContainsString('SPF aligned, DKIM aligned', $this->texts($page, '//*[@data-check="dmarc"]')[0] ?? '');
        self::assertSame(['Score 6.5: tagged as spam'], $this->texts($page, '//*[@data-verdict-score]'));
        self::assertSame(['Tagged from 5, quarantined from 10, refused from 15.'], $this->texts($page, '//*[@data-thresholds]'));
        self::assertSame(['BAYES_HIGH', 'MISSING_DATE', '<script>x</script>'], $this->texts($page, '//table[@data-rules]/tbody/tr/td[1]'), 'highest first; a rule name is text, never markup');
        self::assertSame(['5.0', '1.5', '0'], $this->texts($page, '//table[@data-rules]/tbody/tr/td[2]'));
        self::assertSame(['Defects in the message: missing Date.'], $this->texts($page, '//*[@data-defects]'));
        // the timeline: the connection's three events and the message's ten, in order, each with its raw data
        self::assertSame(['connected', 'helo', 'tls', 'mail_from', 'spf', 'rcpt', 'rcpt', 'data_received', 'dkim', 'dmarc', 'spam_verdict', 'accepted', 'stored'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//*[@data-timeline]/li/@data-event') ?: [])));
        self::assertSame(3, $page->query('//*[@data-timeline]/li[.//*[contains(@class, "badge-gray") and normalize-space()="connection"]]')->length);
        self::assertSame(['nobody@mail.example.com: 550 5.1.1 no such user'], $this->texts($page, '//*[@data-timeline]/li[@data-bad]//*[@data-says]'));
        self::assertSame(['EHLO mx.example.net'], $this->texts($page, '//li[@data-event="helo"]//*[@data-says]'));
        $raw = json_decode((string) $page->query('//li[@data-event="spf"]//*[@data-raw]')->item(0)?->textContent, true);
        self::assertSame('ip4:192.0.2.0/24', $raw['mechanism'] ?? null);

        // the refused message
        $refused = $this->dom($this->browser($owner, 'GET', "$base/" . self::CONN . '.2'));
        self::assertSame('rejected', $refused->query('//*[@data-outcome]/@data-outcome')->item(0)?->nodeValue);
        self::assertSame(['No rule scored.'], $this->texts($refused, '//*[@data-no-rules]'));
        self::assertSame(0, $refused->query('//*[@data-delivered]')->length);
        self::assertSame(['550 5.7.1 spam'], $this->texts($refused, '//li[@data-event="rejected"]//*[@data-says]'));

        // an operator sees them too
        $operator = $this->operatorSession();
        self::assertSame(200, $this->browser($operator, 'GET', $base)->status);
        self::assertSame(200, $this->browser($operator, 'GET', "$base/" . self::CONN . '.1')->status);
    }

    public function testTheTenantsPeopleSeeTracesAndOnlyTheirTenants(): void
    {
        $tenant = $this->mailTenant('Acme', 'mail.example.com', 'one');
        $this->seed($tenant);
        $other = $this->mailTenant('Other', 'other.example.com', 'two');
        $base = "/tenants/{$tenant->publicId}/mail-traces";
        $trace = "$base/" . self::CONN . '.1';

        // #873: members and viewers read the list and one trace (there is nothing to change on either)
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role));
            foreach ([$base, $trace] as $path) {
                $page = $this->browser($session, 'GET', $path);
                self::assertSame(200, $page->status, "$role $path");
                self::assertStringContainsString('friend@example.net', $page->body, "$role $path");
            }
        }
        // a key without mail_traces:read is still refused
        $key = $this->key($tenant, [Scope::MAILBOXES_READ], 'No traces')['secret'];
        self::assertSame(403, $this->http('GET', "/v1/tenants/{$tenant->publicId}/mail-traces", $key)->status);
        // the other tenant's owner: its own list is empty, and Acme's traces are not found from either side
        $theirs = $this->signIn($this->member($other, 'owner', 'owner@other.example.com'));
        $own = $this->dom($this->browser($theirs, 'GET', "/tenants/{$other->publicId}/mail-traces"));
        self::assertSame(1, $own->query('//*[@data-empty]')->length);
        $missing = $this->browser($theirs, 'GET', "/tenants/{$other->publicId}/mail-traces/" . self::CONN . '.1');
        self::assertSame(404, $missing->status);
        self::assertStringContainsString('each tenant sees only its own messages', $missing->body);
        self::assertSame(404, $this->browser($theirs, 'GET', $base)->status);
        self::assertSame(404, $this->browser($theirs, 'GET', $trace)->status);
        self::assertSame(404, $this->browser($theirs, 'GET', "/tenants/{$other->publicId}/mail-traces/not-a-trace")->status);
        // a stranger
        $stranger = $this->signIn($this->plainUser('stranger@example.com'));
        self::assertSame(404, $this->browser($stranger, 'GET', $base)->status);
    }

    /** #2357: a trace arrives about half a minute after its message, so the empty page says to expect that. */
    public function testTheEmptyPageSaysANewMessageTakesUpToAMinute(): void
    {
        $tenant = $this->mailTenant('Acme', 'mail.example.com', 'one');
        $owner = $this->signIn($this->member($tenant, 'owner'));
        $base = "/tenants/{$tenant->publicId}/mail-traces";
        $said = '//*[@data-empty]/p';

        self::assertSame(
            ['No messages yet. Each message the mail server receives for this tenant\'s mail domains is traced here. A new message can take up to a minute to show.'],
            $this->texts($this->dom($this->browser($owner, 'GET', $base)), $said),
        );
        $this->seed($tenant);
        self::assertSame([], $this->texts($this->dom($this->browser($owner, 'GET', $base)), $said), 'gone once there is a message');
    }

    public function testThePagesTurn(): void
    {
        $tenant = $this->mailTenant('Acme', 'mail.example.com', 'one');
        $events = [];
        for ($i = 1; $i <= 55; $i++) {
            $events[] = self::event(self::CONN . ".$i", 1, sprintf('2026-12-06T12:%02d:%02dZ', intdiv($i, 60), $i % 60), 'rcpt', ['code' => 250], 'one@mail.example.com');
        }
        $this->ingest($events);
        $owner = $this->signIn($this->member($tenant, 'owner'));
        $base = "/tenants/{$tenant->publicId}/mail-traces";
        $first = $this->dom($this->browser($owner, 'GET', $base, query: ['recipient' => 'one@mail.example.com']));
        self::assertSame(50, $first->query('//tr[@data-row]')->length);
        self::assertSame(0, $first->query('//*[@data-first-page]')->length);
        $next = (string) $first->query('//*[@data-next-page]/@href')->item(0)?->nodeValue;
        self::assertStringStartsWith("$base?recipient=one%40mail.example.com&cursor=", $next, 'the next page keeps the search');
        parse_str((string) parse_url($next, PHP_URL_QUERY), $query);
        $second = $this->dom($this->browser($owner, 'GET', $base, query: array_map('strval', $query)));
        self::assertSame([self::CONN . '.5', self::CONN . '.4', self::CONN . '.3', self::CONN . '.2', self::CONN . '.1'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($second->query('//tr/@data-row') ?: [])));
        self::assertSame(0, $second->query('//*[@data-next-page]')->length);
        self::assertSame("$base?recipient=one%40mail.example.com", $second->query('//*[@data-first-page]/@href')->item(0)?->nodeValue);
    }

    /** #1755: a forward's events say in words where it goes, what the other server answered, and why it was not sent. */
    public function testTheForwardsAreNamedInWords(): void
    {
        foreach (array_filter(MailTrace::EVENTS, static fn (string $e): bool => str_starts_with($e, 'forward_')) as $event) {
            self::assertArrayHasKey($event, MailTracePages::EVENT_LABELS);
        }
        self::assertSame('To box@in.example.net, 1234 bytes', MailTracePages::describe('forward_queued', ['domain' => 'in.example.net', 'size' => 1234], 'box@in.example.net'));
        self::assertSame(
            'To in.example.net, mx1.example.net (250 2.0.0), TLS 1.3, 1 try',
            MailTracePages::describe('forward_sent', ['domain' => 'in.example.net', 'host' => 'mx1.example.net', 'tls' => 'TLS 1.3', 'code' => 250, 'status' => '2.0.0', 'attempts' => 1, 'waited_s' => 0], null),
        );
        self::assertSame(
            'To in.example.net, mx1.example.net: the receiving server asked to try again later (451), 2 tries, next at 2026-12-22T12:05:00Z',
            MailTracePages::describe('forward_waiting', ['domain' => 'in.example.net', 'host' => 'mx1.example.net', 'code' => 451, 'reason' => 'deferred', 'attempts' => 2, 'next_at' => '2026-12-22T12:05:00Z'], null),
        );
        $failed = ['domain' => 'in.example.net', 'host' => 'mx1.example.net', 'code' => 550, 'status' => '5.7.1', 'reason' => 'refused', 'attempts' => 1];
        self::assertSame('To in.example.net, mx1.example.net: the receiving server refused it (550 5.7.1), 1 try. The mailbox has its copy and a notice', MailTracePages::describe('forward_failed', $failed, null));
        self::assertTrue(MailTracePages::view(['events' => [['trace_id' => 'x.1', 'event' => 'forward_failed', 'at' => '2026-12-22T12:00:00.000000Z', 'address' => null, 'data' => $failed]]], '/m')['timeline'][0]['bad']);
        self::assertSame('To in.example.net: the message is from the mailbox itself', MailTracePages::describe('forward_skipped', ['domain' => 'in.example.net', 'reason' => 'own_address'], null));
        self::assertSame('To the outside address: something new', MailTracePages::describe('forward_skipped', ['reason' => 'something new'], null));
    }

    /** Security first: odd and hostile queries get a page or a form error, never a failure, and nothing is echoed as markup. */
    /** #1554: the connect-time checks are named in words on the trace page. */
    public function testTheConnectChecksAreNamedInWords(): void
    {
        self::assertSame('Reverse DNS', MailTracePages::EVENT_LABELS['rdns']);
        self::assertSame('Blocklists', MailTracePages::EVENT_LABELS['dnsbl']);
        self::assertSame('mail.example.net, which resolves back to the address, 12 ms', MailTracePages::describe('rdns', ['result' => 'pass', 'name' => 'mail.example.net', 'names_checked' => 1, 'ms' => 12], null));
        self::assertSame('other.example.net, which does not resolve back to the address, 30 ms', MailTracePages::describe('rdns', ['result' => 'mismatch', 'name' => 'other.example.net', 'ms' => 30], null));
        self::assertSame('The address has no reverse DNS name, 5 ms', MailTracePages::describe('rdns', ['result' => 'none', 'name' => '', 'ms' => 5], null));
        self::assertSame('Not known: the DNS lookup failed or took too long, 2000 ms', MailTracePages::describe('rdns', ['result' => 'temperror', 'name' => '', 'ms' => 2000], null));

        self::assertSame(
            'Listed by bl.example.org (127.0.0.2, 127.0.0.4), refused at the recipients; sc.example.net: the lookup failed or timed out',
            MailTracePages::describe('dnsbl', ['action' => 'reject', 'zones' => [
                ['zone' => 'bl.example.org', 'listed' => true, 'codes' => ['127.0.0.2', '127.0.0.4'], 'ms' => 4, 'error' => null],
                ['zone' => 'sc.example.net', 'listed' => false, 'codes' => [], 'ms' => 2000, 'error' => 'the lookup failed or timed out'],
            ]], null),
        );
        self::assertSame('Not listed', MailTracePages::describe('dnsbl', ['action' => 'none', 'zones' => [['zone' => 'bl.example.org', 'listed' => false, 'codes' => [], 'ms' => 3, 'error' => null]]], null));
        self::assertSame('Listed by sc.example.net (127.0.0.3), added to the spam score', MailTracePages::describe('dnsbl', ['action' => 'score', 'zones' => [['zone' => 'sc.example.net', 'listed' => true, 'codes' => ['127.0.0.3']]]], null));

        self::assertSame('EHLO mx.example.net', MailTracePages::describe('helo', ['name' => 'mx.example.net', 'esmtp' => true], null));
        self::assertSame(
            'EHLO mail.example.net (matches the reverse DNS name)',
            MailTracePages::describe('helo', ['name' => 'mail.example.net', 'esmtp' => true, 'is_ip_literal' => false, 'fqdn' => true, 'our_name' => false, 'matches_rdns' => true], null),
        );
        self::assertSame(
            "HELO x (not a full domain name; this server's own name, from another host; does not match the reverse DNS name)",
            MailTracePages::describe('helo', ['name' => 'x', 'esmtp' => false, 'is_ip_literal' => false, 'fqdn' => false, 'our_name' => true, 'matches_rdns' => false], null),
        );
        self::assertSame('HELO [192.0.2.1]', MailTracePages::describe('helo', ['name' => '[192.0.2.1]', 'is_ip_literal' => true, 'fqdn' => false, 'matches_rdns' => null], null));
    }

    /** #1705: a copy the domain's catch-all took says so, in words and in the raw data; any other copy says nothing. */
    public function testACatchAllCopySaysHowItWasAccepted(): void
    {
        $tenant = $this->mailTenant('Acme', 'mail.example.com', 'one');
        $store = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE tenant_id = ? AND address = ?', [$tenant->id, 'one@mail.example.com']);
        $this->ingest([
            self::event(self::CONN . '.1', 1, '2026-12-06T12:00:01Z', 'rcpt', ['code' => 250], 'abc123@mail.example.com'),
            self::event(self::CONN . '.1', 1 << 20, '2026-12-06T12:00:02Z', 'stored', ['mailbox' => $store, 'folder' => 'INBOX', 'uid' => 1, 'blob_size' => 2100, 'verdict' => 'accept', 'via' => 'catch_all'], tenant: (string) $tenant->publicId),
        ]);
        $owner = $this->signIn($this->member($tenant, 'owner'));
        $page = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/mail-traces/" . self::CONN . '.1'));
        self::assertSame(["In INBOX, 2100 bytes, through the domain's catch-all"], $this->texts($page, '//li[@data-event="stored"]//*[@data-says]'));
        $raw = json_decode((string) $page->query('//li[@data-event="stored"]//*[@data-raw]')->item(0)?->textContent, true);
        self::assertSame('catch_all', $raw['via'] ?? null);
        self::assertSame('In INBOX, 2100 bytes', MailTracePages::describe('stored', ['folder' => 'INBOX', 'blob_size' => 2100], null));
    }

    public function testFuzzedSearchesNeverFail(): void
    {
        $tenant = $this->mailTenant('Acme', 'mail.example.com', 'one');
        $this->seed($tenant);
        $owner = $this->signIn($this->member($tenant, 'owner'));
        $base = "/tenants/{$tenant->publicId}/mail-traces";
        $values = ['', ' ', '<b>x</b>@example.net', "a\0b@example.net", str_repeat('a', 300) . '@example.net', '%', "'", '"><script>', '2026-13-40T99:99', '9999-12-31T23:59', 'tr_' . str_repeat('A', 26) . '.0', "\u{202e}x@example.net", '../..', '@'];
        $fields = ['recipient', 'sender', 'message_id', 'outcome', 'since', 'until', 'cursor', 'trace'];
        mt_srand(447);
        for ($i = 0; $i < 60; $i++) {
            $query = [];
            foreach ($fields as $field) {
                if (mt_rand(0, 2) === 0) {
                    $query[$field] = $values[mt_rand(0, count($values) - 1)];
                }
            }
            $page = $this->browser($owner, 'GET', $base, query: $query);
            self::assertContains($page->status, [200, 303, 422], json_encode($query, JSON_INVALID_UTF8_SUBSTITUTE) . ': ' . $page->status);
            self::assertStringNotContainsString('<script>', $page->body);
            self::assertStringNotContainsString('<b>x</b>', $page->body);
        }
        // and the trace page reads whatever data an event carries without failing
        foreach ([[], ['signatures' => 'x'], ['signatures' => [1, null, ['result' => ['deep']]]], ['rules' => [['rule' => ['x']], 'y']], ['score' => ['1']], ['code' => 1.5], ['results' => [[]]], ['zones' => 'x', 'result' => ['pass']], ['zones' => [1, null, ['zone' => ['x'], 'codes' => 'y']], 'matches_rdns' => 'yes']] as $data) {
            foreach (array_keys(MailTracePages::EVENT_LABELS) as $event) {
                MailTracePages::view(['trace_id' => 'x', 'events' => [['trace_id' => 'x.1', 'event' => $event, 'at' => '2026-12-06T12:00:00.000000Z', 'address' => null, 'data' => $data]]], '/m');
                self::assertIsString(MailTracePages::describe($event, $data, null));
            }
        }
        self::assertSame([], MailTracePages::view(['events' => 'nope'], '/m')['timeline']);
        // M6.2: a user's Junk and Not-junk actions say how they were done
        self::assertSame('Moved from the inbox to Junk over IMAP', MailTracePages::describe('flagged_spam', ['from' => 'inbox', 'to' => 'junk', 'via' => 'move', 'protocol' => 'imap'], null));
        self::assertSame('Copied from Junk to a folder over JMAP', MailTracePages::describe('flagged_ham', ['from' => 'junk', 'to' => 'other', 'via' => 'copy', 'protocol' => 'jmap'], null));
        self::assertSame('Flagged in Junk', MailTracePages::describe('flagged_spam', ['to' => 'junk', 'via' => 'keyword', 'protocol' => 'smtp'], null));
        self::assertSame('Marked as not junk', MailTracePages::EVENT_LABELS['flagged_ham']);
        // M1.11 part 2: with mixed policies the shared verdict's outcome is not this tenant's; its copy's is
        $mixed = MailTracePages::view(['trace_id' => 'x.1', 'events' => [
            ['trace_id' => 'x.1', 'event' => 'spam_verdict', 'at' => '2026-12-06T12:00:00.000000Z', 'address' => null, 'data' => ['score' => '6.0', 'outcome' => 'quarantine', 'mixed_policies' => true]],
            ['trace_id' => 'x.1', 'event' => 'accepted', 'at' => '2026-12-06T12:00:01.000000Z', 'address' => null, 'data' => ['code' => 250]],
            ['trace_id' => 'x.1', 'event' => 'stored', 'at' => '2026-12-06T12:00:02.000000Z', 'address' => null, 'data' => ['mailbox' => 'mbx_1', 'folder' => 'Junk', 'verdict' => 'tag']],
        ]], '/m');
        self::assertSame(['tag', true], [$mixed['outcome'], $mixed['verdict']['mixed']]);
    }
}
