<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Http\Response;
use Mailkern\MailServer\Import\ImapServerUnreachable;
use Mailkern\MailServer\Import\MailImportRefused;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeImapAccountCheck;
use Mailkern\Tests\Fakes\FakeLinkedAccountCheck;
use Mailkern\Tests\Fakes\FakeMailImportSource;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Every call that makes the mail server dial a host and a port an owner typed, from this installation's address
 * (#1054): the IMAP import's check and the linked account's check, create, update of its connection and check_saved.
 * One limit counts them all, per tenant and per installation (429 probe_limit with Retry-After), a preset's servers
 * are not counted, another port than 993, 465 or 587 is taken only when asked for, and there a failure says only that
 * it failed, so none of them is a port scanner or an oracle for what is open.
 */
final class OutboundProbeLimitTest extends AppTestCase
{
    private const string MAILBOX_PASSWORD = 'mailkern-first-password';
    private const string APP_PASSWORD = 'linked-app-password-never-shown-0123';
    private const string ADDRESS = 'someone@example.net';

    /** The operations that dial a typed server: each is in DIALS, and each is counted. */
    private const array DIALS = ['mailbox_imports.create', 'linked_accounts.check', 'linked_accounts.create', 'linked_accounts.update', 'linked_accounts.check_saved'];

    private FakeLinkedAccountCheck $linked;
    private FakeImapAccountCheck $imap;

    protected function setUp(): void
    {
        parent::setUp();
        $this->linked = new FakeLinkedAccountCheck();
        foreach (['imap.example.net:993', 'smtp.example.net:587', 'imap.example.net:1993', 'smtp.example.net:2525', 'imap.gmail.com:993', 'smtp.gmail.com:465'] as $server) {
            $this->linked->logins["$server/" . self::ADDRESS] = self::APP_PASSWORD;
        }
        $this->services->useLinkedAccountCheck($this->linked);
        $this->imap = new FakeImapAccountCheck();
        $this->services->useMailImportSources(FakeMailImportSource::sources(new FakeMailImportSource($this->clock))->withImap($this->imap));
    }

    public function testEveryCallThatDialsIsCountedForItsTenant(): void
    {
        $a = $this->setUpMailbox('Mail Co');
        $this->services->useOutboundProbeLimits(count(self::DIALS), 1000);
        $id = $this->created($a); // it worked, so it is given back (#2221); from here on every login is refused
        $this->linked->servers = ['imap.example.net:993' => 'sign_in_refused'];
        $calls = $this->dials($a, $id);
        self::assertSame(self::DIALS, array_keys($calls), 'the test covers every call that dials');

        // within the limit each call dials, whatever its answer
        foreach ($calls as $operation => $call) {
            $before = count($this->linked->asked) + count($this->imap->asked);
            $r = $call();
            self::assertNotSame(429, $r->status, "$operation {$r->body}");
            self::assertSame($before + 1, count($this->linked->asked) + count($this->imap->asked), "$operation dialled");
        }
        // over it, each is 429 probe_limit with Retry-After, and nothing is dialled
        $asked = [$this->linked->asked, $this->imap->asked];
        foreach ($calls as $operation => $call) {
            $r = $call();
            self::assertSame([429, 'probe_limit'], [$r->status, $r->data()['code'] ?? null], "$operation {$r->body}");
            $this->assertMatchesResponseSchema($operation, 429, $r->data());
            $after = (int) ($r->headers['Retry-After'] ?? 0);
            self::assertTrue($after >= 1 && $after <= 3600, "$operation Retry-After $after");
            self::assertSame($after, $r->data()['retry_after'] ?? null);
            self::assertStringNotContainsString(self::APP_PASSWORD, $r->body);
        }
        self::assertSame($asked, [$this->linked->asked, $this->imap->asked], 'nothing was dialled over the limit');

        // a preset's servers are fixed and not counted; the calls that do not dial are not limited
        self::assertSame([200, true], $this->checked($this->http('POST', "{$a['linked']}/check", $a['secret'], ['address' => self::ADDRESS, 'preset' => 'gmail', 'password' => self::APP_PASSWORD])));
        $typedGmail = ['address' => self::ADDRESS, 'password' => self::APP_PASSWORD, 'imap' => ['host' => 'imap.gmail.com'], 'smtp' => ['host' => 'smtp.gmail.com']];
        self::assertSame([200, true], $this->checked($this->http('POST', "{$a['linked']}/check", $a['secret'], $typedGmail)), 'typed by hand, a preset\'s own servers are as fixed');
        self::assertSame(200, $this->http('GET', "{$a['linked']}/$id", $a['secret'])->status);
        self::assertSame(200, $this->http('POST', "{$a['linked']}/$id/pause", $a['secret'])->status);

        // the limit is the tenant's: another tenant still dials
        $this->linked->servers = [];
        $b =$this->setUpMailbox('Other Co', 'two@mail2.example.com', 'mail2.example.com');
        self::assertSame([200, true], $this->checked($this->http('POST', "{$b['linked']}/check", $b['secret'], self::ownServers())));
    }

    public function testTheInstallationHasALimitOfItsOwn(): void
    {
        $a = $this->setUpMailbox('Mail Co');
        $b = $this->setUpMailbox('Other Co', 'two@mail2.example.com', 'mail2.example.com');
        $this->services->useOutboundProbeLimits(1000, 2);
        $wrong = self::ownServers(['password' => 'a-wrong-password']);
        self::assertSame([200, false], $this->checked($this->http('POST', "{$a['linked']}/check", $a['secret'], $wrong)));
        self::assertSame([200, false], $this->checked($this->http('POST', "{$a['linked']}/check", $a['secret'], $wrong)));
        $r =$this->http('POST', "{$b['imports']}", $b['secret'], ['source' => 'imap', 'imap' => ['host' => 'imap.example.net', 'username' => 'person', 'password' => 'any']]);
        self::assertSame([429, 'probe_limit'], [$r->status, $r->data()['code'] ?? null], $r->body);
        self::assertStringContainsString('installation', (string) ($r->data()['detail'] ?? ''));
        self::assertSame([], $this->imap->asked);
        // a preset's servers still
        self::assertSame([200, true], $this->checked($this->http('POST', "{$b['linked']}/check", $b['secret'], ['address' => self::ADDRESS, 'preset' => 'gmail', 'password' => self::APP_PASSWORD])));
    }

    /** #2221: over the API too, what worked is given back, up to the mailbox's ceiling, the import's check included. */
    public function testWhatWorkedIsGivenBackUpToTheMailboxsCeiling(): void
    {
        $a = $this->setUpMailbox('Mail Co');
        $this->services->useOutboundProbeLimits(1, 1, 1, 5);
        $this->imap->accounts['imap.example.net:993/person'] = 'right';
        $import = ['source' => 'imap', 'imap' => ['host' => 'imap.example.net', 'username' => 'person', 'password' => 'right']];
        $check = fn (array $change = []): Response => $this->http('POST', "{$a['linked']}/check", $a['secret'], self::ownServers($change));

        $r = $this->http('POST', $a['imports'], $a['secret'], $import);
        self::assertSame(201, $r->status, $r->body);
        self::assertSame([200, true], $this->checked($check()));
        self::assertSame([200, true], $this->checked($check()));
        self::assertSame([200, false], $this->checked($check(['password' => 'a-wrong-password'])));
        self::assertSame(429, $check()->status, 'the one that failed stays counted');

        // the refused one spent nothing: the fifth is let through, the sixth is over the ceiling
        $this->services->useOutboundProbeLimits(1000, 1000, 1, 5);
        self::assertSame([200, true], $this->checked($check()));
        $asked = $this->linked->asked;
        $r = $check();
        self::assertSame([429, 'probe_limit'], [$r->status, $r->data()['code'] ?? null], $r->body);
        self::assertStringContainsString('those that worked included (5)', (string) ($r->data()['detail'] ?? ''));
        $after = (int) ($r->headers['Retry-After'] ?? 0);
        self::assertTrue($after >= 1 && $after <= 3600, "Retry-After $after");
        self::assertSame($asked, $this->linked->asked, 'nothing was dialled over the ceiling');
    }

    public function testALinkedAccountOnAnotherPortIsAskedForAndFailsWithOneReason(): void
    {
        $a = $this->setUpMailbox('Mail Co');
        $odd = self::ownServers([
            'imap' => ['host' => 'imap.example.net', 'port' => 1993, 'allow_any_port' => true],
            'smtp' => ['host' => 'smtp.example.net', 'port' => 2525, 'security' => 'starttls', 'allow_any_port' => true],
        ]);
        // asked for, it is dialled and can work
        self::assertSame([200, true], $this->checked($this->http('POST', "{$a['linked']}/check", $a['secret'], $odd)));
        // whatever goes wrong there is one answer; on the usual ports the reason is told
        foreach (['sign_in_refused', 'certificate_refused', 'tls_unavailable', 'unreachable'] as $outcome) {
            $this->linked->servers = ['imap.example.net:1993' => $outcome, 'smtp.example.net:2525' => $outcome, 'imap.example.net:993' => $outcome, 'smtp.example.net:587' => $outcome];
            $other = $this->http('POST', "{$a['linked']}/check", $a['secret'], $odd)->data();
            self::assertSame(['refused', 'check_failed', 'refused', 'check_failed'], [$other['imap']['state'], $other['imap']['reason'], $other['smtp']['state'], $other['smtp']['reason']], $outcome);
            $usual = $this->http('POST', "{$a['linked']}/check", $a['secret'], self::ownServers())->data();
            self::assertSame($outcome === 'unreachable' ? [null, null] : [$outcome, $outcome], [$usual['imap']['reason'], $usual['smtp']['reason']], $outcome);
            $created = $this->http('POST', $a['linked'], $a['secret'], $odd);
            self::assertSame([422, ['/imap/port' => 'check_failed', '/smtp/port' => 'check_failed']], [$created->status, self::errors($created)], $outcome);
        }
        // the host's address is refused before anything is dialled, and says nothing about the port
        $this->linked->servers = ['imap.example.net:1993' => 'address_refused', 'smtp.example.net:2525' => 'address_refused'];
        self::assertSame(['/imap/host' => 'address_refused', '/smtp/host' => 'address_refused'], self::errors($this->http('POST', $a['linked'], $a['secret'], $odd)));

        // a saved account on another port: check_saved keeps the one answer, and the audit holds no more than it
        $this->linked->servers = [];
        $id = $this->http('POST', $a['linked'], $a['secret'], $odd)->data()['id'] ?? self::fail('not created');
        $this->linked->servers = ['smtp.example.net:2525' => 'tls_unavailable'];
        $saved = $this->http('POST', "{$a['linked']}/$id/check", $a['secret'])->data();
        self::assertSame(['ok', 'check_failed'], [$saved['last_check']['imap']['state'], $saved['last_check']['smtp']['reason']]);
        $this->assertMatchesResponseSchema('linked_accounts.check_saved', 200, $saved);
        $tested = array_map(static fn (string $d): array => json_decode($d, true), array_column($this->db->rows("SELECT detail FROM audit_events WHERE action = 'mailbox.linked_account_tested' ORDER BY id"), 'detail'));
        $told = ['ok', 'check_failed', 'address_refused'];
        $seen = 0;
        foreach ($tested as $d) {
            foreach (['imap', 'smtp'] as $server) {
                if (!str_ends_with($d[$server], ':993') && !str_ends_with($d[$server], ':587')) {
                    self::assertContains($d["{$server}_outcome"], $told, 'another port\'s reason is in no audit: ' . json_encode($d));
                    $seen++;
                }
            }
        }
        self::assertGreaterThan(0, $seen);
        self::assertContains('tls_unavailable', array_column($tested, 'imap_outcome'), 'on the usual ports the audit has the reason');
        $checked = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mailbox.linked_account_checked' ORDER BY id DESC LIMIT 1"), true);
        self::assertSame(['linked_account' => $id, 'outcome' => 'failed', 'imap' => 'ok', 'smtp' => 'check_failed'], $checked);

        // an update that names another port asks for it; one that keeps the server does not ask again
        $version = $saved['version'];
        $r = $this->http('PATCH', "{$a['linked']}/$id", $a['secret'], ['smtp' => ['host' => 'smtp.example.net', 'port' => 2526]], ['If-Match' => "\"v$version\""]);
        self::assertSame([422, ['/smtp/port' => 'port_not_usual']], [$r->status, self::errors($r)]);
        $this->linked->servers = [];
        $r = $this->http('PATCH', "{$a['linked']}/$id", $a['secret'], ['password' => self::APP_PASSWORD], ['If-Match' => "\"v$version\""]);
        self::assertSame(200, $r->status, $r->body);
    }

    public function testAnImportOnAnotherPortFailsWithOneReason(): void
    {
        $a = $this->setUpMailbox('Mail Co');
        $odd = ['source' => 'imap', 'imap' => ['host' => 'imap.example.net', 'port' => 1993, 'allow_any_port' => true, 'username' => 'person', 'password' => 'wrong']];
        $usual = ['source' => 'imap', 'imap' => ['host' => 'imap.example.net', 'username' => 'person', 'password' => 'wrong']];
        foreach (['sign_in_refused' => '/imap/password', 'certificate_refused' => '/imap/port', 'tls_unavailable' => '/imap/port', 'unreachable' => null] as $reason => $pointer) {
            $this->imap->otherwise = $reason === 'unreachable' ? new ImapServerUnreachable('not reached') : new MailImportRefused($reason, "Refused: $reason.");
            $r = $this->http('POST', $a['imports'], $a['secret'], $odd);
            self::assertSame([422, ['/imap/port' => 'check_failed']], [$r->status, self::errors($r)], $reason);
            $r = $this->http('POST', $a['imports'], $a['secret'], $usual);
            self::assertSame($pointer === null ? [503, []] : [422, [$pointer => $reason]], [$r->status, self::errors($r)], $reason);
        }
        $this->imap->otherwise = new MailImportRefused('address_refused', 'Not on the internet.');
        self::assertSame(['/imap/host' => 'address_refused'], self::errors($this->http('POST', $a['imports'], $a['secret'], $odd)));
        // the mail server itself not answering is not the dial's outcome, on any port
        $this->imap->otherwise = new \RuntimeException('The mail server did not answer.');
        self::assertSame(503, $this->http('POST', $a['imports'], $a['secret'], $odd)->status);

        // the audit names the account and the outcome as it was told
        $audit = array_map(static fn (string $d): array => json_decode($d, true), array_column($this->db->rows("SELECT detail FROM audit_events WHERE action = 'mailbox.import_check_failed' ORDER BY id"), 'detail'));
        self::assertSame(['source' => 'imap', 'account' => 'imap.example.net:1993/person', 'outcome' => 'check_failed'], $audit[0]);
        self::assertSame(['check_failed', 'sign_in_refused', 'check_failed', 'certificate_refused', 'check_failed', 'tls_unavailable', 'check_failed', 'source_unreachable', 'address_refused'], array_column($audit, 'outcome'));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_imports'));
    }

    /**
     * Each call that dials, made once: a refused import and a refused create (so the next one dials again), a test,
     * an update of the password and a test of the saved account.
     *
     * @param array{tenant: Tenant, linked: string, imports: string, secret: string} $at
     * @return array<string, \Closure(): Response>
     */
    private function dials(array $at, string $id): array
    {
        return [
            'mailbox_imports.create' => fn (): Response => $this->http('POST', $at['imports'], $at['secret'], ['source' => 'imap', 'imap' => ['host' => 'imap.example.net', 'username' => 'person', 'password' => 'wrong']]),
            'linked_accounts.check' => fn (): Response => $this->http('POST', "{$at['linked']}/check", $at['secret'], self::ownServers()),
            'linked_accounts.create' => fn (): Response => $this->http('POST', $at['linked'], $at['secret'], self::ownServers(['address' => 'other@example.net'])),
            'linked_accounts.update' => function () use ($at, $id): Response {
                $version = $this->http('GET', "{$at['linked']}/$id", $at['secret'])->data()['version'];
                return $this->http('PATCH', "{$at['linked']}/$id", $at['secret'], ['password' => 'a-wrong-password'], ['If-Match' => "\"v$version\""]);
            },
            'linked_accounts.check_saved' => fn (): Response => $this->http('POST', "{$at['linked']}/$id/check", $at['secret']),
        ];
    }

    /** @param array{linked: string, secret: string} $at */
    private function created(array $at): string
    {
        $r = $this->http('POST', $at['linked'], $at['secret'], self::ownServers());
        self::assertSame(201, $r->status, $r->body);
        return $r->data()['id'];
    }

    /** @return array<string, mixed> */
    private static function ownServers(array $change = []): array
    {
        return $change + [
            'address' => self::ADDRESS, 'password' => self::APP_PASSWORD,
            'imap' => ['host' => 'imap.example.net'], 'smtp' => ['host' => 'smtp.example.net', 'security' => 'starttls'],
        ];
    }

    /** @return array{0: int, 1: mixed} */
    private function checked(Response $r): array
    {
        return [$r->status, $r->data()['ok'] ?? $r->body];
    }

    /** @return array<string, string> pointer => code */
    private static function errors(Response $r): array
    {
        $got = [];
        foreach ($r->data()['errors'] ?? [] as $e) {
            $got[$e['pointer']] = $e['code'];
        }
        return $got;
    }

    /** @return array{tenant: Tenant, linked: string, imports: string, secret: string} */
    private function setUpMailbox(string $name, string $address = 'one@mail.example.com', string $domain = 'mail.example.com'): array
    {
        $tenant = $this->tenant($name);
        $actor = $this->operatorActor();
        $this->services->mailDomainService()->create($actor, $tenant->publicId, ['domain' => $domain]);
        $mailbox = $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => $address, 'password' => self::MAILBOX_PASSWORD])->publicId;
        $secret = $this->key($tenant, [Scope::LINKED_ACCOUNTS_READ, Scope::LINKED_ACCOUNTS_WRITE, Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Probe key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox";
        return ['tenant' => $tenant, 'linked' => "$base/linked-accounts", 'imports' => "$base/imports", 'secret' => $secret];
    }
}
