<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\ClientSetup\ClientServers;
use Mailkern\MailServer\ClientSetup\ClientSetup;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\Mailbox;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\FakeDomainConnectHttp;
use Mailkern\Tests\Fakes\FakeLinkedAccountCheck;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Mailkern as a provider of linked accounts (#1840): the preset mailkern has no servers, they are looked up from the
 * address. A domain of this installation uses its own servers, read at each use; another domain is asked for its
 * autoconfig and then its SRV records. Nothing found, a private address and a wrong password are told apart, and a
 * mailbox that does not exist is answered as a wrong password.
 */
final class LinkedAccountMailkernTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string LINKED_PASSWORD = 'linked-mailkern-password-0123';
    private const string HERE = 'two@mail.example.com';
    private const string AUTOCONFIG = 'https://autoconfig.example.net/mail/config-v1.1.xml';
    private const string WELL_KNOWN = 'https://example.net/.well-known/autoconfig/mail/config-v1.1.xml';

    private FakeLinkedAccountCheck $check;
    private FakeDnsResolver $dns;
    private FakeDomainConnectHttp $http;
    private OpenApi $spec;
    private Mailbox $mailbox;
    private Mailbox $two;

    protected function setUp(): void
    {
        parent::setUp();
        $this->check = new FakeLinkedAccountCheck();
        $this->dns = new FakeDnsResolver();
        $this->http = new FakeDomainConnectHttp();
        $this->spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
        $this->installation('mail.mailkern.example', '1993', '1465');
        $tenant = $this->tenant('Mail Co');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'mail.example.com', Actor::system());
        $this->mailbox = $directory->addMailbox($tenant, 'one@mail.example.com', 'mailkern-mailbox-password', Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
        $this->two = $directory->addMailbox($tenant, self::HERE, self::LINKED_PASSWORD, Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
    }

    /** The installation with these client servers, over the same database. */
    private function installation(string $host, string $imaps = '', string $submissions = ''): void
    {
        $this->services = new Services($this->configWith([
            'MAILSERVER_SERVICE_TOKEN' => self::TOKEN, 'MAILSERVER_CLIENT_HOST' => $host,
            'MAILSERVER_CLIENT_IMAPS_PORT' => $imaps, 'MAILSERVER_CLIENT_SUBMISSIONS_PORT' => $submissions,
        ]), $this->clock);
        $this->services->useLinkedAccountCheck($this->check);
        $this->services->useDnsResolver($this->dns);
        $this->services->useDomainConnectHttp($this->http);
    }

    private function takes(string $address, string ...$servers): void
    {
        foreach ($servers as $server) {
            $this->check->logins["$server/$address"] = self::LINKED_PASSWORD;
        }
    }

    private function internal(string $method, string $path, string $body = ''): Response
    {
        $headers = ['authorization' => 'Bearer ' . self::TOKEN, 'content-type' => 'application/json'];
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $headers, [], $body, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }

    private function assertMatches(string $operation, Response $r): void
    {
        self::assertSame(200, $r->status, $r->body);
        $schema = $this->spec->operation($operation)->responses['200'] ?? [];
        self::assertSame([], (new SchemaValidator())->errors(json_decode($r->body, false, 32, JSON_THROW_ON_ERROR), $schema), $r->body);
    }

    /** @param array<string, mixed> $args @return array<string, mixed> */
    private function jmap(string $method, array $args): array
    {
        $r = $this->internal('POST', '/internal/v1/linked-accounts/jmap', json_encode([
            'mailbox' => ['address' => $this->mailbox->address, 'store' => ['tenant' => $this->mailbox->tenantStoreId, 'mailbox' => $this->mailbox->storeId]],
            'method' => $method, 'arguments' => (object) ($args + ['accountId' => 'm1']),
        ], JSON_THROW_ON_ERROR));
        $this->assertMatches('internalLinkedAccountsCall', $r);
        self::assertStringNotContainsString(self::LINKED_PASSWORD, $r->body);
        return $r->data();
    }

    /** @return array<string, mixed> the set's response, for a create with only the address and the password */
    private function link(string $address, string $password = self::LINKED_PASSWORD): array
    {
        return $this->jmap('LinkedAccount/set', ['create' => ['new' => ['address' => $address, 'preset' => 'mailkern', 'password' => $password]]])['response'];
    }

    /** @param array<string, mixed> $patch */
    private function update(string $id, array $patch): void
    {
        $set = $this->jmap('LinkedAccount/set', ['update' => [$id => $patch]])['response'];
        self::assertNull($set['notUpdated'], json_encode($set, JSON_THROW_ON_ERROR));
    }

    /** @return array<string, mixed> */
    private function row(): array
    {
        return $this->db->row('SELECT preset, imap_host, imap_port, smtp_host, smtp_port, smtp_security FROM linked_accounts') ?? [];
    }

    /** @return array<string, mixed> the one account as mk-mail's pull is told of it */
    private function pulled(): array
    {
        $r = $this->internal('GET', '/internal/v1/linked-accounts/pull');
        $this->assertMatches('internalLinkedAccountsPull', $r);
        return $r->data()['linked_accounts'][0];
    }

    private function publishAutoconfig(string $host, int $imaps = 993, int $submissions = 465): void
    {
        $this->dns->publish('autoconfig.example.net', 'A', ['203.0.113.40'])->publish($host, 'A', ['203.0.113.41']);
        $this->http->answer(self::AUTOCONFIG, 200, ClientSetup::autoconfig('example.net', new ClientServers($host, $imaps, $submissions)));
    }

    public function testItIsFirstInTheListWithoutServersAndMarkedAsLookedUp(): void
    {
        $r = $this->internal('GET', '/internal/v1/linked-accounts/capability');
        $this->assertMatches('internalLinkedAccountsCapability', $r);
        $first = $r->data()['presets'][0];
        self::assertSame(['mailkern', 'Mailkern', true], [$first['id'], $first['name'], $first['lookup']]);
        self::assertArrayNotHasKey('imap', $first);
        self::assertArrayNotHasKey('smtp', $first);
        self::assertArrayNotHasKey('lookup', $r->data()['presets'][1], 'only Mailkern is looked up');
    }

    public function testADomainOfThisInstallationUsesItsOwnServersAndFollowsThem(): void
    {
        $found = $this->jmap('LinkedAccount/lookup', ['address' => 'Two@mail.example.com'])['response']['servers'];
        self::assertSame(['source' => 'here', 'imap' => ['host' => 'mail.mailkern.example', 'port' => 1993], 'smtp' => ['host' => 'mail.mailkern.example', 'port' => 1465, 'security' => 'tls']], $found);

        $this->takes(self::HERE, 'mail.mailkern.example:1993', 'mail.mailkern.example:1465');
        $made = $this->link(self::HERE)['created']['new'];
        self::assertSame(['mailkern', self::HERE, 1993, 1465], [$made['preset'], $made['username'], $made['imap']['port'], $made['smtp']['port']]);
        self::assertSame([], [...$this->dns->lookups, ...$this->http->requests], 'nothing is asked on the network');
        self::assertSame('', $this->row()['imap_host'], 'no copy of the servers is kept');
        self::assertSame([true, 'active', 1993], [$this->pulled()['here'], $this->pulled()['state'], $this->pulled()['imap']['port']]);

        // the ports change: the account follows, without a change of its own
        $this->installation('mail.mailkern.example');
        $now = $this->pulled();
        self::assertSame([['host' => 'mail.mailkern.example', 'port' => 993], ['host' => 'mail.mailkern.example', 'port' => 465, 'security' => 'tls'], 1], [$now['imap'], $now['smtp'], $now['version']]);
        $this->takes(self::HERE, 'mail.mailkern.example:993', 'mail.mailkern.example:465');
        self::assertTrue($this->jmap('LinkedAccount/check', ['id' => $made['id']])['response']['check']['ok']);
        self::assertSame(993, $this->jmap('LinkedAccount/get', ['ids' => [$made['id']]])['response']['list'][0]['imap']['port']);

        // without a client host there is nothing to connect to: still listed, so its copy is served, but paused
        $this->installation('');
        self::assertSame('paused', $this->pulled()['state']);
    }

    public function testLeavingThePresetKeepsTheServersAndTakingItAgainDropsThem(): void
    {
        $this->takes(self::HERE, 'mail.mailkern.example:1993', 'mail.mailkern.example:1465');
        $id = $this->link(self::HERE)['created']['new']['id'];
        $this->update($id, ['displayName' => 'Two']);
        self::assertSame('', $this->row()['imap_host'], 'another change leaves the servers alone');
        $this->update($id, ['preset' => null]);
        self::assertEquals(['preset' => null, 'imap_host' => 'mail.mailkern.example', 'imap_port' => 1993, 'smtp_host' => 'mail.mailkern.example', 'smtp_port' => 1465, 'smtp_security' => 'tls'], $this->row());
        self::assertArrayNotHasKey('here', $this->pulled());
        $this->update($id, ['preset' => 'mailkern']);
        self::assertEquals(['preset' => 'mailkern', 'imap_host' => '', 'imap_port' => 0, 'smtp_host' => '', 'smtp_port' => 0, 'smtp_security' => 'tls'], $this->row());
    }

    /** On the test ports too: the servers are the installation's own, so the reason is told. */
    public function testAWrongPasswordAndAMailboxThatDoesNotExistAreAnsweredAlike(): void
    {
        $this->takes(self::HERE, 'mail.mailkern.example:1993', 'mail.mailkern.example:1465');
        $wrong = $this->link(self::HERE, 'not-the-password')['notCreated']['new'];
        self::assertSame(['signInRefused', ['password']], [$wrong['type'], $wrong['properties']]);
        self::assertSame($wrong, $this->link('nobody@mail.example.com', 'not-the-password')['notCreated']['new']);
        $lookup = fn (string $address): mixed => $this->jmap('LinkedAccount/lookup', ['address' => $address])['response']['servers'];
        self::assertSame($lookup(self::HERE), $lookup('nobody@mail.example.com'));
        self::assertSame([], $this->row());
    }

    /**
     * #1850: the mail server connects to itself from one address, and closes it to everyone after a few wrong logins. So
     * the control plane answers a wrong login at its own host, and the mail server is not asked.
     */
    public function testAWrongLoginHereNeverReachesTheMailServer(): void
    {
        $this->takes(self::HERE, 'mail.mailkern.example:1993', 'mail.mailkern.example:1465');
        $check = fn (array $account): array => $this->jmap('LinkedAccount/check', ['account' => $account + ['password' => 'not-the-password']])['response']['check'];
        $wrong = $check(['address' => self::HERE, 'preset' => 'mailkern']);
        self::assertSame([false, 'sign_in_refused', 'sign_in_refused'], [$wrong['ok'], $wrong['imap']['reason'], $wrong['smtp']['reason']]);
        self::assertSame($wrong, $check(['address' => 'nobody@mail.example.com', 'preset' => 'mailkern']), 'a mailbox that does not exist');
        $this->link(self::HERE, 'not-the-password');

        // its host typed by hand, for both servers or for one of them, and another user name
        $own = ['host' => 'mail.mailkern.example', 'port' => 1993, 'allowAnyPort' => true];
        $ownSmtp = ['host' => 'MAIL.mailkern.example'];
        foreach ([[$own, $ownSmtp], [$own, ['host' => 'smtp.example.net']], [['host' => 'imap.example.net'], $ownSmtp]] as [$imap, $smtp]) {
            foreach ([['address' => self::HERE], ['address' => 'person@example.net', 'username' => self::HERE]] as $who) {
                $told = $check($who + ['imap' => $imap, 'smtp' => $smtp]);
                self::assertFalse($told['ok']);
                self::assertSame(isset($imap['port']) ? 'check_failed' : 'sign_in_refused', $told['imap']['reason'], 'a typed port that is not a usual one is told as little as before');
            }
        }
        self::assertSame([], $this->check->asked, 'the mail server was asked to try a wrong login at itself');
        self::assertSame(9, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.linked_account_tested'"), 'each is audited as before');

        // a right one is tested by the mail server as before, and so is any login elsewhere
        $this->services->useOutboundProbeLimits(1000, 1000, 1000);
        self::assertTrue($check(['address' => self::HERE, 'preset' => 'mailkern', 'password' => self::LINKED_PASSWORD])['ok']);
        $check(['address' => 'person@example.net', 'imap' => ['host' => 'imap.example.net'], 'smtp' => ['host' => 'smtp.example.net']]);
        self::assertCount(2, $this->check->asked);
    }

    /**
     * #1850: whoever the mail server lets in still gets in: an app password too, and a right password that may not log
     * in now is still the mail server's to answer, as it closes no address.
     */
    public function testARightLoginHereIsStillTheMailServersToAnswer(): void
    {
        $this->services->useOutboundProbeLimits(1000, 1000, 1000);
        $check = fn (string $password): array => $this->jmap('LinkedAccount/check', ['account' => ['address' => self::HERE, 'preset' => 'mailkern', 'password' => $password]])['response']['check'];
        $app = $this->services->mailboxAppPasswordService()->create(Actor::system(), $this->two->tenantPublicId, $this->two->publicId, ['name' => 'Phone'])['password'];
        $this->takes(self::HERE, 'mail.mailkern.example:1993', 'mail.mailkern.example:1465');
        $check($app);
        self::assertCount(1, $this->check->asked, 'an app password');

        // with an app password in place a wrong one is answered as for any other mailbox
        $wrong = $check(substr($app, 0, 4) . strrev(substr($app, 4)));
        self::assertSame($wrong, $check('not-the-password'));
        self::assertSame('sign_in_refused', $wrong['imap']['reason']);
        self::assertCount(1, $this->check->asked);

        $this->db->execute("UPDATE mailboxes SET protocols = 'imap' WHERE id = ?", [$this->two->id]);
        $check(self::LINKED_PASSWORD);
        $this->db->execute("UPDATE mailboxes SET protocols = 'smtp' WHERE id = ?", [$this->two->id]);
        $check(self::LINKED_PASSWORD);
        self::assertCount(3, $this->check->asked, 'a mailbox that may use only one of the two');
    }

    /** #1850: a wrong login of a mailbox's own person still counts as one of its tries, before its password is looked at. */
    public function testAWrongLoginHereIsStillLimited(): void
    {
        $this->services->useOutboundProbeLimits(100, 100, 2);
        $type = fn (): string => $this->link(self::HERE, 'not-the-password')['notCreated']['new']['type'];
        self::assertSame(['signInRefused', 'signInRefused', 'rateLimit'], [$type(), $type(), $type()]);
        self::assertSame('rateLimit', $this->link(self::HERE)['notCreated']['new']['type'], 'over the limit a right password is not told from a wrong one');
    }

    /** #1850: the pull too: a kept password that no longer works here pauses the account, without a login. */
    public function testAChangedPasswordHerePausesTheAccountBeforeTheMailServerTriesIt(): void
    {
        $this->takes(self::HERE, 'mail.mailkern.example:1993', 'mail.mailkern.example:1465');
        $id = $this->link(self::HERE)['created']['new']['id'];
        $secret = fn (): Response => $this->internal('POST', "/internal/v1/linked-accounts/$id/secret", '{}');
        self::assertSame(['password' => self::LINKED_PASSWORD], $secret()->data());

        $this->db->execute('UPDATE mailboxes SET password_hash = ? WHERE id = ?', [password_hash('another-password-now', PASSWORD_ARGON2ID), $this->two->id]);
        self::assertSame([404, 'no_secret'], [$secret()->status, $secret()->data()['code'] ?? null]);
        $account = $this->jmap('LinkedAccount/get', ['ids' => [$id]])['response']['list'][0];
        self::assertSame(['paused', 'sign_in_refused'], [$account['state'], $account['stateReason']]);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.linked_account_paused'"));
    }

    public function testAnotherInstallationIsFoundByAutoconfig(): void
    {
        $this->publishAutoconfig('mail.other.example');
        $servers = ['imap' => ['host' => 'mail.other.example', 'port' => 993], 'smtp' => ['host' => 'mail.other.example', 'port' => 465, 'security' => 'tls']];
        self::assertSame(['source' => 'autoconfig'] + $servers, $this->jmap('LinkedAccount/lookup', ['address' => 'person@example.net'])['response']['servers']);
        self::assertSame([['url' => self::AUTOCONFIG, 'ip' => '203.0.113.40']], $this->http->requests, 'pinned, and without the address in it');

        $this->takes('person@example.net', 'mail.other.example:993', 'mail.other.example:465');
        $made = $this->link('person@example.net')['created']['new'];
        self::assertSame($servers, ['imap' => $made['imap'], 'smtp' => $made['smtp']]);
        self::assertSame('mail.other.example', $this->row()['imap_host']);
        self::assertArrayNotHasKey('here', $this->pulled());
    }

    public function testTheDomainsOwnWellKnownAddressIsAskedSecond(): void
    {
        $this->publishAutoconfig('mail.other.example');
        $this->http->answer(self::AUTOCONFIG, 302);
        $this->dns->publish('example.net', 'A', ['203.0.113.42']);
        $this->http->answer(self::WELL_KNOWN, 200, ClientSetup::autoconfig('example.net', new ClientServers('mail.other.example')));
        self::assertSame('autoconfig', $this->jmap('LinkedAccount/lookup', ['address' => 'person@example.net'])['response']['servers']['source']);
    }

    public function testAnotherInstallationIsFoundBySrv(): void
    {
        $this->dns->publish('_imaps._tcp.example.org', 'SRV', ['20 1 993 backup.other.example', '10 1 993 mail.other.example'])
            ->publish('_submissions._tcp.example.org', 'SRV', ['0 0 0 .'])
            ->publish('_submission._tcp.example.org', 'SRV', ['0 1 587 mail.other.example'])
            ->publish('mail.other.example', 'A', ['203.0.113.41']);
        $this->takes('person@example.org', 'mail.other.example:993', 'mail.other.example:587');
        self::assertSame('srv', $this->jmap('LinkedAccount/lookup', ['address' => 'person@example.org'])['response']['servers']['source']);
        $made = $this->link('person@example.org')['created']['new'];
        self::assertSame([['host' => 'mail.other.example', 'port' => 993], ['host' => 'mail.other.example', 'port' => 587, 'security' => 'starttls']], [$made['imap'], $made['smtp']]);
    }

    public function testNothingFoundIsSaidUnderTheAddress(): void
    {
        self::assertSame(['accountId' => 'm1', 'servers' => null], $this->jmap('LinkedAccount/lookup', ['address' => 'person@example.net'])['response']);
        $refused = $this->link('person@example.net')['notCreated']['new'];
        self::assertSame(['serversNotFound', ['address']], [$refused['type'], $refused['properties']]);
        self::assertSame([], $this->check->asked, 'the password goes nowhere');
        self::assertSame('invalidArguments', $this->jmap('LinkedAccount/lookup', ['address' => 'no address'])['error']['type']);
    }

    public function testALookupThatPointsAtAPrivateAddressIsRefused(): void
    {
        // the servers it names
        $this->publishAutoconfig('mail.other.example');
        $this->dns->publish('mail.other.example', 'A', ['203.0.113.41', '10.0.0.5']);
        $error = $this->jmap('LinkedAccount/lookup', ['address' => 'person@example.net'])['error'];
        self::assertSame(['addressRefused', ['address']], [$error['type'], $error['properties']]);
        self::assertSame('addressRefused', $this->link('person@example.net')['notCreated']['new']['type']);
        // and the host of the autoconfig itself, which is then never asked
        $this->http->requests = [];
        $this->dns->publish('autoconfig.example.net', 'A', ['192.168.1.10']);
        self::assertSame('serversNotFound', $this->link('person@example.net')['notCreated']['new']['type']);
        self::assertSame([], $this->http->requests);
        self::assertSame([], $this->check->asked, 'the password goes nowhere');
    }

    /** #1054's rule holds for servers a domain's owner names: another port says only that it failed. */
    public function testAnUnusualPortElsewhereDoesNotSayWhatIsOpen(): void
    {
        $this->publishAutoconfig('mail.other.example', 2222, 2525);
        self::assertSame('checkFailed', $this->link('person@example.net')['notCreated']['new']['type']);
    }

    public function testTheLimitCountsATryOnceAndLookupsApart(): void
    {
        $this->services->useOutboundProbeLimits(100, 100, 2);
        $lookup = fn (string $address): array => $this->jmap('LinkedAccount/lookup', ['address' => $address]);
        self::assertSame([null, null], [$lookup('a@example.net')['response']['servers'], $lookup('b@example.net')['response']['servers']]);
        $limited = $lookup('c@example.net')['error'];
        self::assertSame('rateLimit', $limited['type']);
        self::assertGreaterThan(0, $limited['retryAfter']);
        self::assertSame('here', $lookup(self::HERE)['response']['servers']['source'], 'its own domains are not counted');

        $type = fn (string $address): string => $this->link($address)['notCreated']['new']['type'];
        self::assertSame(['serversNotFound', 'signInRefused', 'rateLimit'], [$type('a@example.net'), $type(self::HERE), $type(self::HERE)]);
    }

    /** #2221: a lookup that finds servers, and a link through one, are given back, each up to a ceiling of its own. */
    public function testALookupThatFindsServersIsGivenBackUpToItsCeiling(): void
    {
        $this->publishAutoconfig('mail.other.example');
        $this->takes('person@example.net', 'mail.other.example:993', 'mail.other.example:465');
        $this->services->useOutboundProbeLimits(1, 1, 1, 3);
        $lookup = fn (): array => $this->jmap('LinkedAccount/lookup', ['address' => 'person@example.net']);
        foreach ([1, 2, 3] as $n) {
            self::assertSame('autoconfig', $lookup()['response']['servers']['source'] ?? null, "lookup $n");
        }
        $requests = $this->http->requests;
        self::assertSame('rateLimit', $lookup()['error']['type'] ?? null);
        self::assertSame($requests, $this->http->requests, 'nothing is asked over the ceiling');

        // the tries to sign in are counted apart: a create, and an update that finds the same servers
        $id = $this->link('person@example.net')['created']['new']['id'];
        $this->update($id, ['preset' => 'mailkern']);
        self::assertSame('signInRefused', $this->link('other@example.net', 'not-the-password')['notCreated']['new']['type']);
        $this->services->useOutboundProbeLimits(1000, 1000, 1000, 3);
        self::assertSame('rateLimit', $this->link('other@example.net')['notCreated']['new']['type'], 'the ceiling');
    }
}
