<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Logger;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\Linked\LinkedAccountJmap;
use Mailkern\MailServer\Linked\MailServerLinkedAccountProgress;
use Mailkern\MailServer\Mailbox;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeLinkedAccountCheck;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * Linked accounts over the mailbox's own JMAP session (#1060; mailkern-client's docs/LINKED-ACCOUNTS.md), as mk-mail
 * hands the calls to the internal API: only the signed-in mailbox's own person, only for its own mailbox and only for
 * a mailbox of kind user; the password in no answer, log line or audit entry; SetErrors of the contract's types with
 * L1's pointers; every refusal leaves nothing behind; and the limit of #1054 counted per mailbox too, answered with a
 * retry time.
 */
final class LinkedAccountJmapTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string MAILBOX_PW = 'mailkern-mailbox-password';
    private const string APP_PASSWORD = 'linked-app-password-never-shown-0123';
    private const string WRONG_PASSWORD = 'linked-wrong-password-never-shown-89';
    private const string ADDRESS = 'person@gmail.example';
    private const string OTHER = 'someone@example.net';

    private OpenApi $spec;
    private FakeLinkedAccountCheck $check;
    /** @var resource */
    private $log;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $this->check = new FakeLinkedAccountCheck();
        foreach (['imap.gmail.com:993', 'smtp.gmail.com:465'] as $server) {
            $this->check->logins["$server/" . self::ADDRESS] = self::APP_PASSWORD;
        }
        foreach (['imap.example.net:993', 'smtp.example.net:587'] as $server) {
            $this->check->logins["$server/" . self::OTHER] = self::APP_PASSWORD;
        }
        $this->services->useLinkedAccountCheck($this->check);
        $log = fopen('php://memory', 'w+b');
        self::assertIsResource($log);
        $this->log = $log;
        $this->services->useLogger(new Logger('debug', $this->log));
        $this->spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
    }

    /** @param array<string, string> $headers */
    private function internal(string $method, string $path, mixed $body = null, array $headers = []): Response
    {
        $h = array_change_key_case($headers) + ['authorization' => 'Bearer ' . self::TOKEN, 'content-type' => 'application/json'];
        $raw = $body === null ? '' : (is_string($body) ? $body : json_encode($body, JSON_THROW_ON_ERROR));
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $h, [], $raw, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }

    /**
     * One JMAP method call as mk-mail hands it on, for $mailbox; the answer's response arguments or its error.
     *
     * @param array<string, mixed> $args
     * @return array<string, mixed>
     */
    private function jmap(Mailbox $mailbox, string $method, array $args, int $status = 200): array
    {
        $r = $this->internal('POST', '/internal/v1/linked-accounts/jmap', [
            'mailbox' => ['address' => $mailbox->address, 'store' => ['tenant' => $mailbox->tenantStoreId, 'mailbox' => $mailbox->storeId]],
            'method' => $method,
            'arguments' => (object) ($args + ['accountId' => 'm1']),
        ]);
        self::assertSame($status, $r->status, $r->body);
        $this->assertMatches('internalLinkedAccountsCall', $status, $r->body);
        $this->assertNoPassword($r->body);
        return $r->data();
    }

    /** @param array<string, mixed> $object @return array<string, mixed> the set's response */
    private function create(Mailbox $mailbox, array $object, string $cid = 'new'): array
    {
        return $this->jmap($mailbox, 'LinkedAccount/set', ['create' => [$cid => $object]])['response'];
    }

    /** @return array<string, mixed> */
    private static function gmail(array $change = []): array
    {
        return $change + ['address' => 'Person@Gmail.example', 'displayName' => 'A Person', 'preset' => 'gmail', 'password' => self::APP_PASSWORD];
    }

    /** @return array<string, mixed> */
    private static function ownServers(array $change = []): array
    {
        return $change + ['address' => self::OTHER, 'password' => self::APP_PASSWORD, 'imap' => ['host' => 'imap.example.net'], 'smtp' => ['host' => 'smtp.example.net', 'security' => 'starttls']];
    }

    /** @return array{tenant: Tenant, mailbox: Mailbox} */
    private function setUpMailbox(string $name = 'Mail Co', string $address = 'one@mail.example.com', string $domain = 'mail.example.com'): array
    {
        $tenant = $this->tenant($name);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, $domain, Actor::system());
        $mailbox = $directory->addMailbox($tenant, $address, self::MAILBOX_PW, Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
        return ['tenant' => $tenant, 'mailbox' => $mailbox];
    }

    private function assertMatches(string $operationId, int $status, string $body): void
    {
        $op = $this->spec->operation($operationId);
        self::assertArrayHasKey((string) $status, $op->responses, "$operationId does not describe $status");
        $errors = (new SchemaValidator())->errors(json_decode($body, false, 512, JSON_THROW_ON_ERROR), $op->responses[(string) $status] ?? []);
        self::assertSame([], $errors, "$operationId $status: " . json_encode($errors) . " $body");
    }

    private function assertNoPassword(string $text): void
    {
        foreach ([self::APP_PASSWORD, self::WRONG_PASSWORD, self::MAILBOX_PW] as $secret) {
            self::assertStringNotContainsString($secret, $text);
        }
    }

    private function rowsIn(string $table): int
    {
        return (int) $this->db->value("SELECT COUNT(*) FROM $table");
    }

    /** What the log and the audit hold: never a password. */
    private function assertNoPasswordKept(): void
    {
        rewind($this->log);
        $this->assertNoPassword((string) stream_get_contents($this->log));
        $this->assertNoPassword(json_encode($this->db->rows('SELECT * FROM audit_events'), JSON_THROW_ON_ERROR));
        foreach ($this->db->column('SELECT password_sealed FROM linked_accounts') as $sealed) {
            self::assertStringNotContainsString(self::APP_PASSWORD, (string) $sealed);
        }
    }

    public function testTheCapabilityIsTheServersOwnAndOnlyWithAMailServer(): void
    {
        $r = $this->internal('GET', '/internal/v1/linked-accounts/capability');
        self::assertSame(200, $r->status, $r->body);
        $this->assertMatches('internalLinkedAccountsCapability', 200, $r->body);
        self::assertArrayNotHasKey('maxLinkedAccounts', $r->data(), 'no limit, no number (#2240)');
        self::assertSame(['password'], $r->data()['authMethods']);
        self::assertSame(['mailkern', 'gmail', 'icloud', 'fastmail'], array_column($r->data()['presets'], 'id'));
        self::assertSame(['id' => 'gmail', 'name' => 'Gmail'], array_intersect_key($r->data()['presets'][1], ['id' => 1, 'name' => 1]));
        self::assertSame(['host' => 'smtp.gmail.com', 'port' => 465, 'security' => 'tls'], $r->data()['presets'][1]['smtp']);
        self::assertNotSame('', $r->data()['presets'][1]['password']);
        self::assertSame(LinkedAccountJmap::capability(), $r->data());

        // #2240: the platform's limit, above 100 too, from the next answer on
        $this->services->linkedAccountLimit()->update($this->operatorActor(), 0, ['max_per_mailbox' => 250]);
        $r = $this->internal('GET', '/internal/v1/linked-accounts/capability');
        $this->assertMatches('internalLinkedAccountsCapability', 200, $r->body);
        self::assertSame(250, $r->data()['maxLinkedAccounts'] ?? null);

        // without a mail server to test with, there is nothing to offer, and no call is taken
        $this->services->useLinkedAccountCheck(null);
        $r = $this->internal('GET', '/internal/v1/linked-accounts/capability');
        self::assertSame([404, 'unavailable'], [$r->status, $r->data()['code'] ?? null]);
        $this->assertMatches('internalLinkedAccountsCapability', 404, $r->body);
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $this->jmap($mailbox, 'LinkedAccount/get', ['ids' => null], 404);
        // and the service token is still needed
        self::assertSame(401, $this->internal('GET', '/internal/v1/linked-accounts/capability', null, ['authorization' => 'Bearer wrong'])->status);
    }

    public function testTheMailboxsPersonListsTestsAddsPausesResumesAndRemoves(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();

        $got = $this->jmap($mailbox, 'LinkedAccount/get', ['ids' => null])['response'];
        self::assertSame(['accountId' => 'm1', 'list' => [], 'notFound' => []], array_diff_key($got, ['state' => 1]));
        $empty = $got['state'];

        // a test before saving: a refusal is an answer, nothing is kept either way
        $checked = $this->jmap($mailbox, 'LinkedAccount/check', ['account' => self::gmail(['password' => self::WRONG_PASSWORD])])['response'];
        self::assertSame(['accountId' => 'm1'], array_diff_key($checked, ['check' => 1]));
        self::assertSame([false, 'refused', 'sign_in_refused', 'refused'], [$checked['check']['ok'], $checked['check']['imap']['state'], $checked['check']['imap']['reason'], $checked['check']['smtp']['state']]);
        self::assertTrue($this->jmap($mailbox, 'LinkedAccount/check', ['account' => self::gmail()])['response']['check']['ok']);
        self::assertSame(0, $this->rowsIn('linked_accounts'));

        // create: tested first, then kept, and the object never holds the password
        $set = $this->create($mailbox, self::gmail());
        self::assertSame($empty, $set['oldState']);
        self::assertNotSame($empty, $set['newState']);
        self::assertNull($set['notCreated']);
        $made = $set['created']['new'];
        self::assertMatchesRegularExpression('/^lnk_[0-9A-Z]{26}$/', $made['id']);
        self::assertSame(LinkedAccountJmap::PROPERTIES, array_keys($made));
        self::assertSame([self::ADDRESS, 'A Person', 'gmail', self::ADDRESS, 'password', true, 12, 'active', null], [
            $made['address'], $made['displayName'], $made['preset'], $made['username'], $made['auth'], $made['credentialsHeld'], $made['historyMonths'], $made['state'], $made['stateReason'],
        ]);
        // the JMAP account its mail is served in (#1032): mk-mail's accountId of its own store mailbox
        $store = (string) $this->db->value('SELECT store_id FROM linked_accounts WHERE public_id = ?', [$made['id']]);
        self::assertSame('m' . str_replace('-', '', $store), $made['mailAccountId']);
        self::assertMatchesRegularExpression('/^m[0-9a-f]{32}$/', $made['mailAccountId']);
        self::assertSame(['host' => 'imap.gmail.com', 'port' => 993], $made['imap']);
        self::assertSame(['host' => 'smtp.gmail.com', 'port' => 465, 'security' => 'tls'], $made['smtp']);
        self::assertSame([true, 'ok', 'ok'], [$made['lastCheck']['ok'], $made['lastCheck']['imap']['state'], $made['lastCheck']['smtp']['state']]);
        $id = $made['id'];

        // get: every property, or those asked for; the password never, whatever properties asks for
        $got = $this->jmap($mailbox, 'LinkedAccount/get', ['ids' => [$id, 'lnk_00000000000000000000000000'], 'properties' => ['address', 'password', 'state']])['response'];
        self::assertSame([['id' => $id, 'address' => self::ADDRESS, 'state' => 'active']], $got['list']);
        self::assertSame(['lnk_00000000000000000000000000'], $got['notFound']);
        self::assertSame($set['newState'], $got['state']);
        $unknown = $this->jmap($mailbox, 'LinkedAccount/get', ['ids' => null, 'properties' => ['secret']]);
        self::assertSame('invalidArguments', $unknown['error']['type']);

        // update: the name and how far back; then pause and resume through state
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['displayName' => 'Another Name', 'historyMonths' => null]]])['response'];
        self::assertSame([$id => null], $set['updated']);
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['state' => 'paused']]])['response'];
        self::assertSame([$id => null], $set['updated']);
        $now = $this->jmap($mailbox, 'LinkedAccount/get', ['ids' => [$id]])['response']['list'][0];
        self::assertSame(['Another Name', null, 'paused', 'by_person'], [$now['displayName'], $now['historyMonths'], $now['state'], $now['stateReason']]);
        $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['state' => 'active']]]);
        self::assertSame(['active', null], array_values(array_intersect_key($this->jmap($mailbox, 'LinkedAccount/get', ['ids' => [$id]])['response']['list'][0], ['state' => 1, 'stateReason' => 1])));
        // active again on an active account changes nothing
        self::assertSame([$id => null], $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['state' => 'active']]])['response']['updated']);

        // a new password is tested first; a refused one changes nothing
        $before = $this->db->row('SELECT password_sealed, version FROM linked_accounts');
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['password' => self::WRONG_PASSWORD]]])['response'];
        self::assertSame(['type' => 'signInRefused', 'properties' => ['password']], array_intersect_key($set['notUpdated'][$id], ['type' => 1, 'properties' => 1]));
        self::assertSame($before, $this->db->row('SELECT password_sealed, version FROM linked_accounts'));

        // the saved account tested again with its kept password; the outcome is kept
        $this->check->servers = ['smtp.gmail.com:465' => 'tls_unavailable'];
        $saved = $this->jmap($mailbox, 'LinkedAccount/check', ['id' => $id])['response']['check'];
        self::assertSame([false, 'ok', 'tls_unavailable'], [$saved['ok'], $saved['imap']['state'], $saved['smtp']['reason']]);
        self::assertSame('tls_unavailable', $this->jmap($mailbox, 'LinkedAccount/get', ['ids' => [$id]])['response']['list'][0]['lastCheck']['smtp']['reason']);
        $this->check->servers = [];

        // remove: the person's choice for the copied mail is asked for, and audited
        $refused = $this->jmap($mailbox, 'LinkedAccount/set', ['destroy' => [$id]]);
        self::assertSame('invalidArguments', $refused['error']['type']);
        self::assertSame(1, $this->rowsIn('linked_accounts'));
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['destroy' => [$id], 'onDestroyKeepMail' => true])['response'];
        self::assertSame([$id], $set['destroyed']);
        self::assertSame(0, $this->rowsIn('linked_accounts'));
        self::assertSame(['notFound'], array_column($this->jmap($mailbox, 'LinkedAccount/set', ['destroy' => [$id], 'onDestroyKeepMail' => false])['response']['notDestroyed'], 'type'));

        // the audit: the console's events, with the mailbox as the actor
        $events = $this->db->rows("SELECT action, actor_type, actor_id, actor_label, target_public_id, detail FROM audit_events WHERE action LIKE 'mailbox.linked_account%' ORDER BY id");
        self::assertSame([
            'mailbox.linked_account_tested', 'mailbox.linked_account_tested', 'mailbox.linked_account_created', 'mailbox.linked_account_updated',
            'mailbox.linked_account_paused', 'mailbox.linked_account_resumed', 'mailbox.linked_account_tested', 'mailbox.linked_account_checked', 'mailbox.linked_account_removed',
        ], array_column($events, 'action'));
        self::assertSame(['mailbox'], array_values(array_unique(array_column($events, 'actor_type'))));
        self::assertSame([(string) $mailbox->id], array_values(array_unique(array_map('strval', array_column($events, 'actor_id')))));
        self::assertSame([$mailbox->address], array_values(array_unique(array_column($events, 'actor_label'))));
        self::assertSame([$mailbox->publicId], array_values(array_unique(array_column($events, 'target_public_id'))));
        self::assertSame(['linked_account' => $id, 'address' => self::ADDRESS, 'keep_mail' => true], json_decode((string) $events[8]['detail'], true));
        self::assertSame($tenant->id, (int) $this->db->value("SELECT tenant_id FROM audit_events WHERE action = 'mailbox.linked_account_created'"));
        $this->assertNoPasswordKept();
    }

    public function testEveryRefusalIsTheContractsSetErrorAndLeavesNothingBehind(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $this->services->useOutboundProbeLimits(1000, 1000, 1000);
        $refusals = [
            'signInRefused' => [self::gmail(['password' => self::WRONG_PASSWORD]), ['password']],
            'certificateRefused' => [self::ownServers(), ['smtp/port'], ['smtp.example.net:587' => 'certificate_refused']],
            'tlsUnavailable' => [self::ownServers(), ['imap/port'], ['imap.example.net:993' => 'tls_unavailable']],
            'addressRefused' => [self::ownServers(), ['imap/host', 'smtp/host'], ['imap.example.net:993' => 'address_refused', 'smtp.example.net:587' => 'address_refused']],
            'serverUnreachable' => [self::ownServers(), [], ['imap.example.net:993' => 'unreachable']],
            'ownAddress' => [self::gmail(['address' => 'ONE@mail.example.com']), ['address']],
            'invalidProperties' => [self::ownServers(['imap' => ['host' => '10.0.0.1', 'port' => 99999], 'historyMonths' => -1]), ['imap/host', 'imap/port', 'historyMonths']],
            'checkFailed' => [self::ownServers(['imap' => ['host' => 'imap.example.net', 'port' => 1993, 'allowAnyPort' => true]]), ['imap/port'], ['imap.example.net:1993' => 'tls_unavailable']],
        ];
        foreach ($refusals as $type => [$object, $properties]) {
            $this->check->servers = $refusals[$type][2] ?? [];
            $set = $this->create($mailbox, $object);
            self::assertNull($set['created'], $type);
            $error = $set['notCreated']['new'];
            self::assertSame($type, $error['type'], json_encode($error));
            self::assertSame($properties, $error['properties'] ?? [], $type);
            self::assertIsString($error['description'], $type);
            self::assertSame($set['oldState'], $set['newState'], "$type changed nothing");
        }
        $this->check->servers = [];
        // a port that is not a usual one is asked for, in JMAP's name
        $error = $this->create($mailbox, self::ownServers(['smtp' => ['host' => 'smtp.example.net', 'port' => 2525]]))['notCreated']['new'];
        self::assertSame(['invalidProperties', ['smtp/port']], [$error['type'], $error['properties']]);
        self::assertStringContainsString('allowAnyPort: true', $error['description']);
        self::assertStringNotContainsString('allow_any_port', $error['description']);
        // properties a client may not set, and a body that is not an object
        $error = $this->create($mailbox, self::gmail(['credentialsHeld' => true, 'state' => 'paused']))['notCreated']['new'];
        self::assertSame(['invalidProperties', ['credentialsHeld', 'state']], [$error['type'], $error['properties']]);
        self::assertSame('invalidProperties', $this->jmap($mailbox, 'LinkedAccount/set', ['create' => ['new' => [1, 2]]])['response']['notCreated']['new']['type']);
        self::assertSame(0, $this->rowsIn('linked_accounts'));

        // alreadyLinked and, with a limit set (#2240), limitReached
        $this->services->linkedAccountLimit()->update($this->operatorActor(), 0, ['max_per_mailbox' => 10]);
        $id = $this->create($mailbox, self::gmail())['created']['new']['id'];
        self::assertSame('alreadyLinked', $this->create($mailbox, self::gmail())['notCreated']['new']['type']);
        for ($i = 2; $i <= 10; $i++) {
            $this->check->logins["imap.example.net:993/n$i@example.net"] = self::APP_PASSWORD;
            $this->check->logins["smtp.example.net:587/n$i@example.net"] = self::APP_PASSWORD;
            self::assertNull($this->create($mailbox, self::ownServers(['address' => "n$i@example.net"]))['notCreated'], "account $i");
        }
        self::assertSame('limitReached', $this->create($mailbox, self::ownServers(['address' => 'eleven@example.net']))['notCreated']['new']['type']);
        self::assertSame(10, $this->rowsIn('linked_accounts'));

        // an update: the address cannot change, an unknown state, an unknown id
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['address' => 'other@gmail.example'], 'lnk_00000000000000000000000000' => ['displayName' => 'x']]])['response'];
        self::assertSame(['invalidProperties', ['address']], [$set['notUpdated'][$id]['type'], $set['notUpdated'][$id]['properties']]);
        self::assertSame('notFound', $set['notUpdated']['lnk_00000000000000000000000000']['type']);
        self::assertSame(['invalidProperties', ['state']], array_values(array_intersect_key($this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['state' => 'gone']]])['response']['notUpdated'][$id], ['type' => 1, 'properties' => 1])));

        // a resume with no kept password (the mailbox was deleted and restored) is noPassword, and changes nothing
        $this->db->execute("UPDATE linked_accounts SET state = 'paused', state_reason = 'mailbox_deleted', password_sealed = NULL WHERE public_id = ?", [$id]);
        $version = (int) $this->db->value('SELECT version FROM linked_accounts WHERE public_id = ?', [$id]);
        $error = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['state' => 'active', 'displayName' => 'Changed']]])['response']['notUpdated'][$id];
        self::assertSame(['noPassword', ['password']], [$error['type'], $error['properties']]);
        self::assertSame([$version, 'paused', 'A Person'], array_values($this->db->row('SELECT version, state, display_name FROM linked_accounts WHERE public_id = ?', [$id]) ?? []));
        // with the password in the same update, it is tested, kept, and resumed
        self::assertSame([$id => null], $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['state' => 'active', 'password' => self::APP_PASSWORD]]])['response']['updated']);
        self::assertSame('active', $this->db->value('SELECT state FROM linked_accounts WHERE public_id = ?', [$id]));

        // ifInState, a set that is too large, unknown arguments, a check that is not an account
        self::assertSame('stateMismatch', $this->jmap($mailbox, 'LinkedAccount/set', ['ifInState' => 'not-the-state', 'destroy' => [$id], 'onDestroyKeepMail' => false])['error']['type']);
        $many = [];
        for ($i = 0; $i <= LinkedAccountJmap::MAX_IN_SET; $i++) {
            $many["c$i"] = self::gmail();
        }
        self::assertSame('requestTooLarge', $this->jmap($mailbox, 'LinkedAccount/set', ['create' => $many])['error']['type']);
        // each create, and each change of the login or a server, logs in first: one of them a call
        $two = $this->jmap($mailbox, 'LinkedAccount/set', ['create' => ['a' => self::ownServers(['address' => 'a@example.net'])], 'update' => [$id => ['password' => self::APP_PASSWORD]]]);
        self::assertSame('requestTooLarge', $two['error']['type']);
        self::assertSame([$id => null], $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['password' => self::APP_PASSWORD, 'displayName' => 'Again']]])['response']['updated']);
        self::assertSame('invalidArguments', $this->jmap($mailbox, 'LinkedAccount/set', ['wipe' => true])['error']['type']);
        self::assertSame('invalidArguments', $this->jmap($mailbox, 'LinkedAccount/check', ['account' => self::gmail(), 'id' => $id])['error']['type']);
        $invalid = $this->jmap($mailbox, 'LinkedAccount/check', ['account' => ['address' => 'not an address', 'preset' => 'gmail', 'password' => self::APP_PASSWORD]])['error'];
        self::assertSame(['invalidArguments', ['address']], [$invalid['type'], $invalid['properties']]);
        self::assertSame('invalidArguments', $this->jmap($mailbox, 'LinkedAccount/check', ['id' => 'lnk_00000000000000000000000000'])['error']['type']);
        self::assertSame(10, $this->rowsIn('linked_accounts'));

        // no mail server to test with: serverUnavailable for a check, and for a create
        $this->check->down = true;
        self::assertSame('serverUnavailable', $this->jmap($mailbox, 'LinkedAccount/check', ['account' => self::gmail()])['error']['type']);
        $this->assertNoPasswordKept();
    }

    public function testOnlyTheMailboxsOwnPersonReachesItsOwnAccounts(): void
    {
        ['tenant' => $tenant, 'mailbox' => $one] = $this->setUpMailbox();
        $directory = $this->services->mailDirectory();
        $two = $directory->addMailbox($tenant, 'two@mail.example.com', self::MAILBOX_PW, Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
        ['mailbox' => $elsewhere] = $this->setUpMailbox('Other Co', 'three@mail2.example.com', 'mail2.example.com');
        $id = $this->create($one, self::gmail())['created']['new']['id'];
        $snapshot = fn (): array => [$this->db->rows('SELECT * FROM linked_accounts ORDER BY id'), $this->rowsIn('audit_events')];
        $before = $snapshot();

        // another mailbox, of the tenant or of another, sees none of them and reaches none of them
        foreach ([$two, $elsewhere] as $other) {
            $got = $this->jmap($other, 'LinkedAccount/get', ['ids' => null])['response'];
            self::assertSame([], $got['list']);
            self::assertSame([$id], $this->jmap($other, 'LinkedAccount/get', ['ids' => [$id]])['response']['notFound']);
            $set = $this->jmap($other, 'LinkedAccount/set', ['update' => [$id => ['state' => 'paused', 'password' => self::APP_PASSWORD]], 'destroy' => [$id], 'onDestroyKeepMail' => false])['response'];
            self::assertSame(['notFound', 'notFound'], [$set['notUpdated'][$id]['type'], $set['notDestroyed'][$id]['type']]);
            self::assertSame('invalidArguments', $this->jmap($other, 'LinkedAccount/check', ['id' => $id])['error']['type']);
        }
        self::assertSame($before, $snapshot(), 'nothing of the first mailbox changed');

        // the internal call must name one live mailbox: its address and its own store ids
        $mixed = $this->internal('POST', '/internal/v1/linked-accounts/jmap', ['mailbox' => ['address' => $two->address, 'store' => ['tenant' => $one->tenantStoreId, 'mailbox' => $one->storeId]], 'method' => 'LinkedAccount/get', 'arguments' => ['accountId' => 'm1']]);
        self::assertSame([403, 'may_not_link'], [$mixed->status, $mixed->data()['code'] ?? null]);
        $this->assertMatches('internalLinkedAccountsCall', 403, $mixed->body);

        // a shared mailbox never signs in and is never let in here
        $this->services->sharedMailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'team@mail.example.com']);
        $shared = $directory->mailbox('team@mail.example.com') ?? self::fail('no shared mailbox');
        self::assertTrue($shared->shared);
        $this->jmap($shared, 'LinkedAccount/get', ['ids' => null], 403);
        $this->jmap($shared, 'LinkedAccount/set', ['create' => ['new' => self::gmail()]], 403);
        $this->jmap($shared, 'LinkedAccount/check', ['account' => self::gmail()], 403);

        // a mailbox paused, or with JMAP off, or of a tenant that is suspended, may not
        $this->db->execute("UPDATE mailboxes SET state = 'paused' WHERE id = ?", [$two->id]);
        $this->jmap($two, 'LinkedAccount/get', ['ids' => null], 403);
        $this->db->execute("UPDATE mailboxes SET state = 'active', protocols = 'imap,smtp' WHERE id = ?", [$two->id]);
        $this->jmap($two, 'LinkedAccount/get', ['ids' => null], 403);

        // a tenant member who is not the mailbox's person cannot: the owner methods take only the mailbox itself,
        // and the console's linked accounts are its owners' alone
        $member = $this->actorFor($this->member($tenant, 'member'));
        foreach ([$member, $this->operatorActor(), Actor::system()] as $actor) {
            try {
                $this->services->linkedAccountService()->listAsOwner($actor);
                self::fail('a person who is not the mailbox listed its linked accounts');
            } catch (Failure $f) {
                self::assertSame([403, 'not_the_mailbox'], [$f->status, $f->errorCode]);
            }
        }
        $session = $this->signIn($this->member($tenant, 'member'));
        $console = $this->httpAs($session, 'GET', "/v1/tenants/{$tenant->publicId}/mailboxes/{$one->publicId}/linked-accounts");
        self::assertSame(403, $console->status, $console->body);
        // a mailbox actor of another mailbox's id is not that mailbox
        $forged = Actor::mailbox($two->id, $one->publicId, $one->address, $tenant->id, $tenant->publicId);
        try {
            $this->services->linkedAccountService()->listAsOwner($forged);
            self::fail('a mailbox reached another one\'s linked accounts');
        } catch (Failure $f) {
            self::assertSame([403, 'may_not_link'], [$f->status, $f->errorCode]);
        }
        self::assertSame($before[0], $this->db->rows('SELECT * FROM linked_accounts ORDER BY id'));
    }

    public function testTheLimitCountsPerMailboxAndAnswersWithARetryTime(): void
    {
        ['tenant' => $tenant, 'mailbox' => $one] = $this->setUpMailbox();
        $two = $this->services->mailDirectory()->addMailbox($tenant, 'two@mail.example.com', self::MAILBOX_PW, Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
        $this->services->useOutboundProbeLimits(1000, 1000, 3);

        // three failed tests of the mailbox, a preset's servers too, then the limit; what worked is given back (#2221)
        $id = $this->create($one, self::gmail())['created']['new']['id'];
        foreach ([self::gmail(...), self::ownServers(...), self::gmail(...)] as $account) {
            self::assertFalse($this->jmap($one, 'LinkedAccount/check', ['account' => $account(['password' => self::WRONG_PASSWORD])])['response']['check']['ok']);
        }
        $asked = $this->check->asked;
        $audit = $this->rowsIn('audit_events');

        $limited = $this->jmap($one, 'LinkedAccount/check', ['account' => self::gmail()])['error'];
        self::assertSame('rateLimit', $limited['type']);
        self::assertTrue($limited['retryAfter'] >= 1 && $limited['retryAfter'] <= 3600, (string) $limited['retryAfter']);
        self::assertStringContainsString('mailbox', $limited['description']);
        $saved = $this->jmap($one, 'LinkedAccount/check', ['id' => $id])['error'];
        self::assertSame('rateLimit', $saved['type']);
        $created = $this->jmap($one, 'LinkedAccount/set', ['create' => ['new' => self::ownServers()]])['response'];
        $updated = $this->jmap($one, 'LinkedAccount/set', ['update' => [$id => ['password' => self::APP_PASSWORD]]])['response'];
        foreach ([$created['notCreated']['new'], $updated['notUpdated'][$id]] as $error) {
            self::assertSame('rateLimit', $error['type']);
            self::assertGreaterThanOrEqual(1, $error['retryAfter']);
        }
        self::assertSame($asked, $this->check->asked, 'nothing was dialled over the limit');
        self::assertSame(1, $this->rowsIn('linked_accounts'), 'a limited create keeps nothing');
        self::assertSame($audit, $this->rowsIn('audit_events'));

        // what does not dial is not limited
        $this->jmap($one, 'LinkedAccount/set', ['update' => [$id => ['state' => 'paused', 'displayName' => 'Renamed']]]);
        self::assertSame('paused', $this->jmap($one, 'LinkedAccount/get', ['ids' => [$id]])['response']['list'][0]['state']);

        // the limit is the mailbox's own: another mailbox of the tenant still tests
        self::assertTrue($this->jmap($two, 'LinkedAccount/check', ['account' => self::gmail()])['response']['check']['ok']);

        // and the tenant's limit (#1054) covers the mailbox's calls as well
        $this->services->useOutboundProbeLimits(0, 1000, 1000);
        $error = $this->jmap($two, 'LinkedAccount/check', ['account' => self::ownServers()])['error'];
        self::assertSame('rateLimit', $error['type']);
        self::assertStringContainsString('tenant', $error['description']);
        $this->assertNoPasswordKept();
    }

    /** #2221: a person who sets up their own accounts is not locked out, at the limits as they are. */
    public function testFifteenAccountsLinkedInARowAreNotLimited(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        foreach (range(1, 15) as $n) {
            $address = "person$n@example.net";
            foreach (['imap.example.net:993', 'smtp.example.net:587'] as $server) {
                $this->check->logins["$server/$address"] = self::APP_PASSWORD;
            }
            $account = self::ownServers(['address' => $address]);
            // as the webmail does: "Test", then the account is added, which tests it again
            self::assertTrue($this->jmap($mailbox, 'LinkedAccount/check', ['account' => $account])['response']['check']['ok'] ?? false, "test $n");
            $set = $this->create($mailbox, $account);
            self::assertNull($set['notCreated'], "account $n: " . json_encode($set['notCreated']));
        }
        self::assertSame(15, $this->rowsIn('linked_accounts'));
    }

    /** SIGN-1 (#2221): wrong passwords stay limited, and signing in to an account of one's own clears none of them. */
    public function testTheEleventhTryAfterTenWrongPasswordsIsRefusedAlsoWithSuccessesInBetween(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $check = fn (string $password): array => $this->jmap($mailbox, 'LinkedAccount/check', ['account' => self::gmail(['password' => $password])]);
        foreach (range(1, 10) as $n) {
            self::assertFalse($check(self::WRONG_PASSWORD)['response']['check']['ok'] ?? null, "guess $n");
            if ($n < 10) {
                self::assertTrue($check(self::APP_PASSWORD)['response']['check']['ok'] ?? null, "own account after guess $n");
            }
        }
        $asked = $this->check->asked;
        self::assertSame('rateLimit', $check(self::WRONG_PASSWORD)['error']['type'] ?? null);
        self::assertSame('rateLimit', $check(self::APP_PASSWORD)['error']['type'] ?? null, 'a right password is not told from a wrong one');
        self::assertSame($asked, $this->check->asked);
    }

    public function testTheConsoleKeepsItsOwnRulesAndCountsNoMailbox(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $this->services->useOutboundProbeLimits(1000, 1000, 1);
        $secret = $this->key($tenant, [Scope::LINKED_ACCOUNTS_READ, Scope::LINKED_ACCOUNTS_WRITE], 'Linked key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/{$mailbox->publicId}/linked-accounts";
        foreach ([1, 2, 3] as $n) {
            self::assertSame(200, $this->http('POST', "$base/check", $secret, ['address' => self::ADDRESS, 'preset' => 'gmail', 'password' => self::APP_PASSWORD])->status, "console check $n");
        }
        $r = $this->http('POST', $base, $secret, ['address' => self::ADDRESS, 'preset' => 'gmail', 'password' => self::APP_PASSWORD]);
        self::assertSame(201, $r->status, $r->body);
        // what the console made, the mailbox's person sees, and the other way round
        self::assertSame([$r->data()['id']], array_column($this->jmap($mailbox, 'LinkedAccount/get', ['ids' => null])['response']['list'], 'id'));
        self::assertSame('api_key', $this->db->value("SELECT actor_type FROM audit_events WHERE action = 'mailbox.linked_account_created'"), 'the console\'s create is the key\'s, not the mailbox\'s');
    }

    /**
     * #1155 S4: how far back a new account's pull goes. No choice (left out, null, or the empty value the add screen
     * sent) is 12 months; all of it is 0, shown as null. An account linked with all of it keeps it until it is changed.
     */
    public function testANewAccountWithoutAHistoryChoiceGetsTwelveMonths(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $this->services->useOutboundProbeLimits(1000, 1000, 1000);
        $made = [];
        foreach (['left out' => [], 'null' => ['historyMonths' => null], 'empty' => ['historyMonths' => ''], 'all' => ['historyMonths' => 0], 'six' => ['historyMonths' => 6]] as $case => $history) {
            $address = str_replace(' ', '-', $case) . '@gmail.example';
            foreach (['imap.gmail.com:993', 'smtp.gmail.com:465'] as $server) {
                $this->check->logins["$server/$address"] = self::APP_PASSWORD;
            }
            $object = array_diff_key(self::gmail(['address' => $address] + $history), $history === [] ? ['historyMonths' => 1] : []);
            $set = $this->create($mailbox, $object);
            self::assertNull($set['notCreated'], "$case: " . json_encode($set['notCreated']));
            $made[$case] = $set['created']['new'];
        }
        self::assertSame(['left out' => 12, 'null' => 12, 'empty' => 12, 'all' => null, 'six' => 6], array_map(static fn (array $a): ?int => $a['historyMonths'], $made));
        $stored = [];
        foreach ($made as $case => $a) {
            $v = $this->db->value('SELECT history_months FROM linked_accounts WHERE public_id = ?', [$a['id']]);
            $stored[$case] = $v === null ? null : (int) $v;
        }
        self::assertSame(['left out' => 12, 'null' => 12, 'empty' => 12, 'all' => null, 'six' => 6], $stored, 'as kept, which is what mk-mail pulls by');

        // an account with all of it keeps it through other changes; null or 0 on an update is all of it, as before
        $all = $made['all']['id'];
        $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$all => ['displayName' => 'Renamed']]]);
        $twelve = $made['null']['id'];
        self::assertSame([$twelve => null], $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$twelve => ['historyMonths' => null]]])['response']['updated']);
        $six = $made['six']['id'];
        self::assertSame([$six => null], $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$six => ['historyMonths' => 0]]])['response']['updated']);
        $now = array_column($this->jmap($mailbox, 'LinkedAccount/get', ['ids' => [$all, $twelve, $six], 'properties' => ['historyMonths']])['response']['list'], 'historyMonths', 'id');
        self::assertSame([$all => null, $twelve => null, $six => null], $now);
        // an empty value on an update is not a number of months
        $bad = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$six => ['historyMonths' => '']]])['response'];
        self::assertSame(['historyMonths'], $bad['notUpdated'][$six]['properties']);
    }

    /**
     * #1155 S4: progress is how far mk-mail says each account has got, asked once a get with the mailbox's own store
     * ids; null when mk-mail does not tell, and not asked when not shown.
     */
    public function testProgressIsWhatTheMailServerTellsOfEachAccount(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $mk = new FakeMailboxData();
        $this->services->useLinkedAccountProgress(new MailServerLinkedAccountProgress($mk));
        $id = $this->create($mailbox, self::gmail())['created']['new']['id'];
        $made = $this->create($mailbox, self::ownServers(), 'other')['created']['other'];
        self::assertNull($made['progress'], 'a new account: not known yet');
        $other = $made['id'];

        $mk->answer(MailServerLinkedAccountProgress::PROGRESS, 200, ['accounts' => [
            $id => ['state' => 'copying', 'pulled' => 7620, 'total' => 19000, 'last_sync' => '2026-12-16T05:00:00Z'],
            'lnk_00000000000000000000000000' => ['state' => 'in_step', 'pulled' => 1, 'total' => 1, 'last_sync' => null], // not the mailbox's
        ]]);
        $list = array_column($this->jmap($mailbox, 'LinkedAccount/get', ['ids' => null])['response']['list'], 'progress', 'id');
        $want = [$id => ['state' => 'copying', 'pulled' => 7620, 'total' => 19000, 'lastSync' => '2026-12-16T05:00:00Z'], $other => null];
        ksort($list);
        ksort($want);
        self::assertSame($want, $list);
        self::assertSame([[MailServerLinkedAccountProgress::PROGRESS, ['tenant_store_id' => $mailbox->tenantStoreId, 'mailbox_store_id' => $mailbox->storeId]]], $mk->calls, 'asked once, for the mailbox itself');

        // in step, with the total not counted; asked for by name
        $mk->answer(MailServerLinkedAccountProgress::PROGRESS, 200, ['accounts' => [$id => ['state' => 'in_step', 'pulled' => 12, 'total' => null, 'last_sync' => '2026-12-16T06:01:02Z']]]);
        self::assertSame([['id' => $id, 'progress' => ['state' => 'inStep', 'pulled' => 12, 'total' => null, 'lastSync' => '2026-12-16T06:01:02Z']]],
            $this->jmap($mailbox, 'LinkedAccount/get', ['ids' => [$id], 'properties' => ['progress']])['response']['list']);

        // not shown: not asked
        $mk->calls = [];
        $this->jmap($mailbox, 'LinkedAccount/get', ['ids' => [$id], 'properties' => ['state']]);
        self::assertSame([], $mk->calls);

        // what does not read, and a mail server that does not answer: null, and the rest of the account as always
        foreach ([
            [200, ['accounts' => [$id => ['state' => 'copying', 'pulled' => -1, 'total' => 3, 'last_sync' => null]]]],
            [200, ['accounts' => [$id => ['state' => 'done', 'pulled' => 1, 'total' => 3, 'last_sync' => null]]]],
            [200, ['accounts' => [$id => ['state' => 'copying', 'pulled' => 1, 'total' => 3, 'last_sync' => 'yesterday']]]],
            [200, ['accounts' => 'none']],
            [503, ['code' => 'unavailable']],
        ] as $n => [$status, $body]) {
            $mk->answer(MailServerLinkedAccountProgress::PROGRESS, $status, $body);
            $got = $this->jmap($mailbox, 'LinkedAccount/get', ['ids' => [$id]])['response']['list'][0];
            self::assertNull($got['progress'], "answer $n");
            self::assertSame('active', $got['state']);
        }
        $mk->fail = true;
        $got = $this->jmap($mailbox, 'LinkedAccount/get', ['ids' => [$id]])['response']['list'][0];
        self::assertSame([null, self::ADDRESS], [$got['progress'], $got['address']]);
    }
}
