<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Api\SchemaValidator;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\ClientSetup\ClientServers;
use Mailkern\MailServer\ClientSetup\ClientSetup;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\Mailbox;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeAutoconfigHttp;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\FakeLinkedAccountCheck;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The preset `mailkern` (work item #1840): a linked account that needs only the address and the password, its servers
 * found from the address. On a mail domain served here they are this installation's own, read at each use; elsewhere
 * the domain's autoconfig names them, else its SRV records. Nothing private is asked or connected to, every lookup is
 * limited, and nobody learns whether a mailbox exists.
 */
final class LinkedAccountMailkernTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string PW_ONE = 'mailkern-password-of-one';
    private const string PW_TWO = 'mailkern-password-of-two';
    private const string PW_OTHER = 'password-at-the-other-server';
    private const string WRONG = 'not-the-password-of-anyone';
    private const string HERE = 'mail.mailkern.example';
    private const string THERE = 'mail.other-mailkern.example';
    private const string OTHER = 'person@other.example';
    private const string AUTOCONFIG = 'https://autoconfig.other.example/mail/config-v1.1.xml';
    private const string WELL_KNOWN = 'https://other.example/.well-known/autoconfig/mail/config-v1.1.xml';
    private const string IP = '93.184.216.34';

    private FakeLinkedAccountCheck $check;
    private FakeDnsResolver $dns;
    private FakeAutoconfigHttp $http;
    private OpenApi $spec;
    private Tenant $mailTenant;
    private Mailbox $one;

    protected function setUp(): void
    {
        parent::setUp();
        $this->check = new FakeLinkedAccountCheck();
        $this->dns = new FakeDnsResolver();
        $this->http = new FakeAutoconfigHttp();
        $this->spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
        $this->ports('', '');
        $this->mailTenant = $this->tenant('Mail Co');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($this->mailTenant, 'mail.example.com', Actor::system());
        $this->one = $directory->addMailbox($this->mailTenant, 'one@mail.example.com', self::PW_ONE, Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
        $directory->addMailbox($this->mailTenant, 'two@mail.example.com', self::PW_TWO, Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
    }

    /** The installation as it is after a start with these ports for mail clients ('' for 993 and 465). */
    private function ports(string $imaps, string $submissions): void
    {
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN, 'MAILSERVER_CLIENT_HOST' => self::HERE,
            'MAILSERVER_CLIENT_IMAPS_PORT' => $imaps, 'MAILSERVER_CLIENT_SUBMISSIONS_PORT' => $submissions]), $this->clock);
        $this->services->useLinkedAccountCheck($this->check);
        $this->services->useDnsResolver($this->dns);
        $this->services->useAutoconfigHttp($this->http);
    }

    private function internal(string $method, string $path, string $body = ''): Response
    {
        $headers = ['authorization' => 'Bearer ' . self::TOKEN, 'content-type' => 'application/json'];
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $headers, [], $body, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }

    /** @param array<string, mixed> $args @return array<string, mixed> the call's response or error */
    private function jmap(string $method, array $args): array
    {
        $r = $this->internal('POST', '/internal/v1/linked-accounts/jmap', json_encode([
            'mailbox' => ['address' => $this->one->address, 'store' => ['tenant' => $this->one->tenantStoreId, 'mailbox' => $this->one->storeId]],
            'method' => $method,
            'arguments' => (object) ($args + ['accountId' => 'm1']),
        ], JSON_THROW_ON_ERROR));
        self::assertSame(200, $r->status, $r->body);
        foreach ([self::PW_ONE, self::PW_TWO, self::PW_OTHER, self::WRONG] as $secret) {
            self::assertStringNotContainsString($secret, $r->body);
        }
        return $r->data();
    }

    /** @return array<string, mixed> */
    private function test(string $address, string $password): array
    {
        return $this->jmap('LinkedAccount/check', ['account' => ['address' => $address, 'preset' => 'mailkern', 'password' => $password]]);
    }

    /** @return array<string, mixed> the answer of a create */
    private function add(string $address, string $password): array
    {
        return $this->jmap('LinkedAccount/set', ['create' => ['new' => ['address' => $address, 'preset' => 'mailkern', 'password' => $password]]])['response'];
    }

    /** @return array<string, mixed> */
    private function account(string $id): array
    {
        return $this->jmap('LinkedAccount/get', ['ids' => [$id]])['response']['list'][0];
    }

    /** The other installation takes this login, and its host has a public address. */
    private function otherInstallation(int $imaps = 993, int $submissions = 465): void
    {
        $this->dns->publish(self::THERE, 'A', [self::IP]);
        $this->check->logins[self::THERE . ":$imaps/" . self::OTHER] = self::PW_OTHER;
        $this->check->logins[self::THERE . ":$submissions/" . self::OTHER] = self::PW_OTHER;
    }

    private function autoconfigThere(string $host = self::THERE): string
    {
        $this->dns->publish('autoconfig.other.example', 'A', [self::IP]);
        $xml = ClientSetup::autoconfig('other.example', new ClientServers($host));
        $this->http->answer(self::AUTOCONFIG, $xml);
        return $xml;
    }

    private function srvThere(string $host = self::THERE): void
    {
        $this->dns->publish('_imaps._tcp.other.example', 'SRV', ["10 1 993 $host"]);
        $this->dns->publish('_submissions._tcp.other.example', 'SRV', ["10 1 465 $host"]);
    }

    /** @return list<array<string, mixed>> the details of the audited lookups */
    private function lookups(): array
    {
        return array_map(static fn (mixed $d): array => json_decode((string) $d, true), $this->db->column("SELECT detail FROM audit_events WHERE action = 'mailbox.linked_account_looked_up' ORDER BY id"));
    }

    public function testAnAddressOnADomainServedHereUsesThisInstallationsServersWithoutALookup(): void
    {
        foreach ([993, 465] as $port) {
            $this->check->logins[self::HERE . ":$port/two@mail.example.com"] = self::PW_TWO;
        }
        self::assertSame(['servers' => null], $this->jmap('LinkedAccount/check', ['lookup' => 'two@mail.example.com'])['response']['lookup']);
        $tested = $this->test('Two@Mail.example.com', self::PW_TWO)['response']['check'];
        self::assertTrue($tested['ok']);
        self::assertSame(['ok', 'imap', 'smtp', 'servers'], array_keys($tested));
        self::assertNull($tested['servers'], 'its own servers need no naming');

        $id = $this->add('two@mail.example.com', self::PW_TWO)['created']['new']['id'];
        $account = $this->account($id);
        self::assertSame(['mailkern', ['host' => self::HERE, 'port' => 993], ['host' => self::HERE, 'port' => 465, 'security' => 'tls'], 12],
            [$account['preset'], $account['imap'], $account['smtp'], $account['historyMonths']]);
        self::assertSame([[], []], [$this->dns->lookups, $this->http->requests], 'nothing was asked over the network');
        self::assertSame([], $this->lookups());
    }

    public function testAMailboxOnAnotherInstallationIsFoundByItsAutoconfig(): void
    {
        $this->otherInstallation();
        $this->autoconfigThere();
        $there = ['source' => 'autoconfig', 'imap' => ['host' => self::THERE, 'port' => 993], 'smtp' => ['host' => self::THERE, 'port' => 465, 'security' => 'tls']];

        // the servers can be shown before a password is sent to them
        self::assertSame(['servers' => $there], $this->jmap('LinkedAccount/check', ['lookup' => self::OTHER])['response']['lookup']);
        self::assertSame([], $this->check->asked);
        $tested = $this->test(self::OTHER, self::PW_OTHER)['response']['check'];
        self::assertSame([true, $there], [$tested['ok'], $tested['servers']]);
        $id = $this->add(self::OTHER, self::PW_OTHER)['created']['new']['id'];
        self::assertSame([$there['imap'], $there['smtp']], [$this->account($id)['imap'], $this->account($id)['smtp']]);

        self::assertSame([self::AUTOCONFIG . ' at ' . self::IP], array_values(array_unique($this->http->requests)), 'pinned to the checked address, and the mailbox is not named');
        self::assertCount(3, $this->lookups());
        self::assertSame(['address' => self::OTHER, 'outcome' => 'ok', 'source' => 'autoconfig', 'imap' => self::THERE . ':993', 'smtp' => self::THERE . ':465'], $this->lookups()[0]);

        // the console's API names them too
        $secret = $this->key($this->mailTenant, [Scope::LINKED_ACCOUNTS_READ, Scope::LINKED_ACCOUNTS_WRITE], 'Linked key')['secret'];
        $r = $this->http('POST', "/v1/tenants/{$this->mailTenant->publicId}/mailboxes/{$this->one->publicId}/linked-accounts/check", $secret, ['address' => self::OTHER, 'preset' => 'mailkern', 'password' => self::PW_OTHER]);
        self::assertSame([200, $there], [$r->status, $r->data()['servers'] ?? null], $r->body);
        $this->assertMatchesResponseSchema('linked_accounts.check', 200, $r->data());
    }

    public function testAutoconfigIsFoundOnTheDomainItselfAndThroughARedirect(): void
    {
        $this->otherInstallation();
        $xml = $this->autoconfigThere();
        $this->http->answer(self::AUTOCONFIG, 'no such page', 404);
        $this->dns->publish('other.example', 'A', [self::IP]);
        $this->dns->publish('setup.other-mailkern.example', 'A', ['93.184.216.35']);
        $this->http->redirect(self::WELL_KNOWN, 'https://setup.other-mailkern.example/other.xml');
        $this->http->answer('https://setup.other-mailkern.example/other.xml', $xml);
        self::assertSame('autoconfig', $this->test(self::OTHER, self::PW_OTHER)['response']['check']['servers']['source']);
        self::assertSame([self::AUTOCONFIG . ' at ' . self::IP, self::WELL_KNOWN . ' at ' . self::IP, 'https://setup.other-mailkern.example/other.xml at 93.184.216.35'], $this->http->requests);
    }

    public function testAMailboxOnAnotherInstallationIsFoundByItsSrvRecords(): void
    {
        $this->otherInstallation();
        $this->dns->publish('_imaps._tcp.other.example', 'SRV', ['20 9 993 spare.other-mailkern.example', '10 1 993 ' . self::THERE]);
        $this->dns->publish('_submissions._tcp.other.example', 'SRV', ['10 1 465 ' . self::THERE]);
        $tested = $this->test(self::OTHER, self::PW_OTHER)['response']['check'];
        self::assertSame([true, 'srv', self::THERE], [$tested['ok'], $tested['servers']['source'], $tested['servers']['imap']['host']]);
        self::assertArrayHasKey('new', $this->add(self::OTHER, self::PW_OTHER)['created']);

        // sending with STARTTLS alone will do; reading without TLS from the first byte does not
        $this->dns->publish('_submissions._tcp.other.example', 'SRV', ['0 0 0 .']);
        $this->dns->publish('_submission._tcp.other.example', 'SRV', ['10 1 587 ' . self::THERE]);
        self::assertSame(['host' => self::THERE, 'port' => 587, 'security' => 'starttls'], $this->jmap('LinkedAccount/check', ['lookup' => self::OTHER])['response']['lookup']['servers']['smtp']);
        $this->dns->remove('_imaps._tcp.other.example', 'SRV');
        $this->dns->publish('_imap._tcp.other.example', 'SRV', ['10 1 143 ' . self::THERE]);
        self::assertSame('serversNotFound', $this->jmap('LinkedAccount/check', ['lookup' => self::OTHER])['error']['type']);
    }

    public function testNothingFoundIsAnErrorOnTheAddress(): void
    {
        $answers = [
            $this->test(self::OTHER, self::PW_OTHER)['error'],
            $this->jmap('LinkedAccount/check', ['lookup' => self::OTHER])['error'],
            $this->add(self::OTHER, self::PW_OTHER)['notCreated']['new'],
        ];
        // an answer that names servers without TLS, or that is no clientConfig, is nothing found too
        $plain = str_replace('<socketType>SSL</socketType>', '<socketType>plain</socketType>', $this->autoconfigThere());
        foreach ([$plain, '<html>Not found</html>', '<!DOCTYPE x [<!ENTITY h "' . self::THERE . '">]>' . $plain, ''] as $body) {
            $this->http->answer(self::AUTOCONFIG, $body);
            $answers[] = $this->test(self::OTHER, self::PW_OTHER)['error'];
        }
        foreach ($answers as $error) {
            self::assertSame(['serversNotFound', ['address']], [$error['type'], $error['properties']]);
            self::assertStringContainsString('other.example', $error['description']);
        }
        self::assertSame([], $this->check->asked, 'no password was sent anywhere');
        self::assertSame(['address' => self::OTHER, 'outcome' => 'servers_not_found'], $this->lookups()[0]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM linked_accounts'));

        // what is no address is not looked up
        self::assertSame(['invalidArguments', ['lookup']], array_values(array_intersect_key($this->jmap('LinkedAccount/check', ['lookup' => 'nobody'])['error'], ['type' => 1, 'properties' => 1])));
        $both = $this->jmap('LinkedAccount/check', ['lookup' => self::OTHER, 'id' => 'lnk_x'])['error'];
        self::assertSame('invalidArguments', $both['type']);
        self::assertCount(count($answers), $this->lookups());
    }

    public function testALookupThatPointsAtAPrivateAddressIsRefused(): void
    {
        $this->services->useOutboundProbeLimits(1000, 1000, 1000); // more lookups than an hour allows
        $refused = function (string $what): void {
            $error = $this->jmap('LinkedAccount/check', ['lookup' => self::OTHER])['error'] ?? [];
            self::assertSame(['addressRefused', ['address']], [$error['type'] ?? null, $error['properties'] ?? null], $what);
            $error = $this->add(self::OTHER, self::PW_OTHER)['notCreated']['new'];
            self::assertSame(['addressRefused', ['address']], [$error['type'], $error['properties']], $what);
        };

        // the autoconfig host itself: it is never asked
        foreach (['10.0.0.5', '127.0.0.1', '169.254.169.254', '192.168.1.1', '100.64.0.1', '198.18.0.1'] as $ip) {
            $this->dns->publish('autoconfig.other.example', 'A', [self::IP, $ip]);
            $refused("autoconfig at $ip");
        }
        foreach (['::1', 'fd00::1', '::ffff:10.0.0.1', '64:ff9b::a00:1', '2002:a00:1::1'] as $ip) {
            $this->dns->publish('autoconfig.other.example', 'A', [])->publish('autoconfig.other.example', 'AAAA', [$ip]);
            $refused("autoconfig at $ip");
        }
        self::assertSame([], $this->http->requests);

        // a redirect to one, by name; and a redirect to an address, another port or http is not followed
        $this->dns->remove('autoconfig.other.example', 'AAAA');
        $this->dns->publish('autoconfig.other.example', 'A', [self::IP])->publish('inside.other.example', 'A', ['10.0.0.5']);
        $this->http->redirect(self::AUTOCONFIG, 'https://inside.other.example/config.xml');
        $refused('a redirect');
        foreach (['https://10.0.0.5/config.xml', 'https://autoconfig.other.example:8443/x', 'http://autoconfig.other.example/x', '//inside.other.example/x'] as $to) {
            $this->http->redirect(self::AUTOCONFIG, $to);
            self::assertSame('serversNotFound', $this->jmap('LinkedAccount/check', ['lookup' => self::OTHER])['error']['type'], $to);
        }
        self::assertSame([self::AUTOCONFIG . ' at ' . self::IP], array_values(array_unique($this->http->requests)));

        // the servers named, by autoconfig and by SRV
        $this->autoconfigThere('inside.other.example');
        $refused('the servers of autoconfig');
        $this->http->answer(self::AUTOCONFIG, '', 404);
        $this->srvThere('inside.other.example');
        $refused('the servers of the SRV records');
        self::assertSame([], $this->check->asked, 'nothing was connected to');
        self::assertSame('address_refused', $this->lookups()[0]['outcome']);
    }

    public function testAnUnknownMailboxAnswersLikeAWrongPassword(): void
    {
        // here: neither reaches the mail server, whose limit of wrong logins from one address is everyone's
        $wrong = $this->test('two@mail.example.com', self::WRONG)['response'];
        self::assertSame([false, 'sign_in_refused', 'sign_in_refused'], [$wrong['check']['ok'], $wrong['check']['imap']['reason'], $wrong['check']['smtp']['reason']]);
        self::assertSame($wrong, $this->test('nobody@mail.example.com', self::WRONG)['response']);
        $create = $this->add('two@mail.example.com', self::WRONG)['notCreated']['new'];
        self::assertSame(['signInRefused', ['password']], [$create['type'], $create['properties']]);
        self::assertSame($create, $this->add('nobody@mail.example.com', self::WRONG)['notCreated']['new']);
        // typed by hand, this installation's servers answer the same way
        $typed = ['imap' => ['host' => self::HERE], 'smtp' => ['host' => self::HERE], 'password' => self::WRONG];
        $byHand = $this->jmap('LinkedAccount/check', ['account' => $typed + ['address' => 'two@mail.example.com']])['response']['check'];
        self::assertSame('sign_in_refused', $byHand['imap']['reason']);
        self::assertSame([], $this->check->asked);

        // on another installation: its refusal is told alike
        $this->otherInstallation();
        $this->autoconfigThere();
        self::assertSame($this->test(self::OTHER, self::WRONG)['response'], $this->test('nobody@other.example', self::WRONG)['response']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM linked_accounts'));
    }

    public function testAChangeOfThePortsIsFollowedByAnAccountAlreadyLinked(): void
    {
        $this->ports('1993', '1465');
        foreach ([1993, 1465] as $port) {
            $this->check->logins[self::HERE . ":$port/two@mail.example.com"] = self::PW_TWO;
        }
        $id = $this->add('two@mail.example.com', self::PW_TWO)['created']['new']['id'];
        $listed = fn (): array => $this->internal('GET', '/internal/v1/linked-accounts/pull')->data()['linked_accounts'][0];
        self::assertSame([1993, 1465, true, 1], [$listed()['imap']['port'], $listed()['smtp']['port'], $listed()['own_servers'], $listed()['version']]);
        // on the ports it names itself, the test says what is wrong
        $this->check->servers[self::HERE . ':1993'] = 'certificate_refused';
        self::assertSame('certificate_refused', $this->test('two@mail.example.com', self::PW_TWO)['response']['check']['imap']['reason']);

        $this->ports('', '');
        foreach ([993, 465] as $port) {
            $this->check->logins[self::HERE . ":$port/two@mail.example.com"] = self::PW_TWO;
        }
        $this->check->asked = [];
        self::assertSame([993, 465], [$this->account($id)['imap']['port'], $this->account($id)['smtp']['port']]);
        self::assertSame([['host' => self::HERE, 'port' => 993], ['host' => self::HERE, 'port' => 465, 'security' => 'tls'], true], [$listed()['imap'], $listed()['smtp'], $listed()['own_servers']]);
        $this->assertPullSchema();
        self::assertTrue($this->jmap('LinkedAccount/check', ['id' => $id])['response']['check']['ok']);
        $updated = $this->jmap('LinkedAccount/set', ['update' => [$id => ['password' => self::PW_TWO]]])['response'];
        self::assertNull($updated['notUpdated'] ?? null);
        self::assertSame(array_fill(0, 2, 'imap ' . self::HERE . ':993/two@mail.example.com smtp ' . self::HERE . ':465/tls/two@mail.example.com'), $this->check->asked);

        // without the preset the row counts, so it gets the servers of now, not those of when it was linked
        $this->db->execute('UPDATE linked_accounts SET imap_port = 1993, smtp_port = 1465');
        $this->jmap('LinkedAccount/set', ['update' => [$id => ['imap' => ['host' => self::HERE], 'smtp' => ['host' => self::HERE]]]]);
        self::assertSame([null, 993, 465], array_values($this->db->row('SELECT preset, imap_port, smtp_port FROM linked_accounts')));
        self::assertArrayNotHasKey('own_servers', $listed());
    }

    public function testAPasswordThatNoLongerWorksHerePausesTheAccountWithoutALogin(): void
    {
        foreach ([993, 465] as $port) {
            $this->check->logins[self::HERE . ":$port/two@mail.example.com"] = self::PW_TWO;
        }
        $id = $this->add('two@mail.example.com', self::PW_TWO)['created']['new']['id'];
        self::assertSame(['password' => self::PW_TWO], $this->internal('POST', "/internal/v1/linked-accounts/$id/secret", '{}')->data());
        $this->db->execute('UPDATE mailboxes SET password_hash = ? WHERE address = ?', [password_hash('another-password-now', PASSWORD_ARGON2ID), 'two@mail.example.com']);
        $r = $this->internal('POST', "/internal/v1/linked-accounts/$id/secret", '{}');
        self::assertSame([404, 'no_secret'], [$r->status, $r->data()['code'] ?? null]);
        self::assertSame(['paused', 'sign_in_refused'], [$this->account($id)['state'], $this->account($id)['stateReason']]);
    }

    public function testEveryLookupCountsAsOneOfTheMailboxsTries(): void
    {
        $this->services->useOutboundProbeLimits(1000, 1000, 3);
        $this->otherInstallation();
        $this->autoconfigThere();
        self::assertArrayHasKey('response', $this->jmap('LinkedAccount/check', ['lookup' => self::OTHER]));
        self::assertTrue($this->test(self::OTHER, self::PW_OTHER)['response']['check']['ok'], 'the lookup and its test are one try');
        self::assertFalse($this->test('two@mail.example.com', self::WRONG)['response']['check']['ok']);
        $requests = count($this->http->requests);
        foreach ([$this->jmap('LinkedAccount/check', ['lookup' => self::OTHER]), $this->test(self::OTHER, self::PW_OTHER), $this->test('two@mail.example.com', self::PW_TWO)] as $limited) {
            self::assertSame('rateLimit', $limited['error']['type']);
            self::assertGreaterThanOrEqual(1, $limited['error']['retryAfter']);
        }
        self::assertCount($requests, $this->http->requests, 'nothing was asked over the limit');
        // and the tenant's limit holds for the preset, as its servers are not fixed ones
        $this->services->useOutboundProbeLimits(0, 1000, 1000);
        self::assertSame('rateLimit', $this->test(self::OTHER, self::PW_OTHER)['error']['type']);
    }

    private function assertPullSchema(): void
    {
        $errors = (new SchemaValidator())->errors(json_decode($this->internal('GET', '/internal/v1/linked-accounts/pull')->body, false, 16, JSON_THROW_ON_ERROR), $this->spec->operation('internalLinkedAccountsPull')->responses['200'] ?? []);
        self::assertSame([], $errors);
    }
}
