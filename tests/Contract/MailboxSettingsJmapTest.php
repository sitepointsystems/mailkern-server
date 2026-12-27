<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Logger;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\Mailbox;
use Mailkern\MailServer\MailboxSettingsRules;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Unit\MailboxSettingsRulesTest;

/**
 * A mailbox's settings document over JMAP (#2236): the control plane's half, as mk-mail hands the calls to the internal
 * API with the mailbox that signed in. A mailbox reads and saves its own document only; a save made from another version
 * than the saved one is refused; unknown keys and oversized documents are refused; nothing of it is logged or cached.
 */
final class MailboxSettingsJmapTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string CANARY = 'canary-7f3a91@example.com';

    private OpenApi $spec;
    /** @var resource */
    private $log;
    private Tenant $tenant;
    private Mailbox $one;
    private Mailbox $two;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $log = fopen('php://memory', 'w+b');
        self::assertIsResource($log);
        $this->log = $log;
        $this->services->useLogger(new Logger('debug', $this->log));
        $this->spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
        $this->tenant = $this->tenant('Settings tenant');
        $this->services->mailDirectory()->addDomain($this->tenant, 'mail.example.com', Actor::system());
        $this->one = $this->mailbox($this->tenant, 'one@mail.example.com');
        $this->two = $this->mailbox($this->tenant, 'two@mail.example.com');
    }

    /** @param list<string> $protocols */
    private function mailbox(Tenant $tenant, string $address, array $protocols = ['imap', 'smtp', 'jmap']): Mailbox
    {
        return $this->services->mailDirectory()->addMailbox($tenant, $address, 'mailkern-mailbox-password', Actor::system(), 5_000_000, null, $protocols);
    }

    /** @param string $arguments the call's arguments as JSON, so an object and a list stay what they are */
    private function send(string $address, string $storeTenant, string $storeMailbox, string $method, string $arguments, string $token = self::TOKEN): Response
    {
        $raw = '{"mailbox":' . json_encode(['address' => $address, 'store' => ['tenant' => $storeTenant, 'mailbox' => $storeMailbox]], JSON_THROW_ON_ERROR)
            . ',"method":' . json_encode($method, JSON_THROW_ON_ERROR) . ',"arguments":' . $arguments . '}';
        $h = ['authorization' => 'Bearer ' . $token, 'content-type' => 'application/json'];
        return $this->services->httpKernel()->handle(new Request('POST', '/internal/v1/mailbox-settings/jmap', 'int-' . bin2hex(random_bytes(4)), $h, [], $raw, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }

    private function jmapCall(Mailbox $m, string $method, string $arguments): Response
    {
        return $this->send($m->address, $m->tenantStoreId, $m->storeId, $method, $arguments);
    }

    /** @return array<string, mixed> */
    private function answer(Mailbox $m, string $method, string $arguments): array
    {
        $r = $this->jmapCall($m, $method, $arguments);
        self::assertSame(200, $r->status, $r->body);
        self::assertSame('no-store', $r->headers['Cache-Control'] ?? null, 'a personal answer is not kept (DATA-6)');
        $errors = (new SchemaValidator())->errors(json_decode($r->body, false, 512, JSON_THROW_ON_ERROR), $this->spec->operation('internalMailboxSettingsCall')->responses['200'] ?? []);
        self::assertSame([], $errors, $r->body);
        return $r->data();
    }

    /** @return array<string, mixed> */
    private function get(Mailbox $m): array
    {
        return $this->answer($m, 'MailboxSettings/get', '{}')['response'];
    }

    /**
     * @param array<string, mixed> $settings
     * @return array<string, mixed>
     */
    private function set(Mailbox $m, int $version, array $settings): array
    {
        return $this->answer($m, 'MailboxSettings/set', json_encode(['version' => $version, 'settings' => (object) $settings], JSON_THROW_ON_ERROR));
    }

    public function testAMailboxSavesItsSettingsAndReadsThemBack(): void
    {
        $none = $this->jmapCall($this->one, 'MailboxSettings/get', '{}');
        self::assertSame('{"response":{"version":0,"settings":{},"updatedAt":null}}', $none->body, 'nothing saved yet, and the settings are an object');

        $saved = $this->set($this->one, 0, MailboxSettingsRulesTest::full())['response'];
        self::assertSame(['version', 'updatedAt'], array_keys($saved));
        self::assertSame(1, $saved['version']);
        self::assertSame(['version' => 1, 'settings' => MailboxSettingsRulesTest::full(), 'updatedAt' => $saved['updatedAt']], $this->get($this->one));

        // the whole document is replaced, and an empty one is a saved one
        self::assertSame(2, $this->set($this->one, 1, ['theme' => 'light'])['response']['version']);
        self::assertSame(['theme' => 'light'], $this->get($this->one)['settings']);
        self::assertSame(3, $this->set($this->one, 2, [])['response']['version']);
        self::assertSame([3, []], [$this->get($this->one)['version'], $this->get($this->one)['settings']]);
    }

    public function testASaveFromAnotherVersionIsRefusedAndChangesNothing(): void
    {
        self::assertSame('stateMismatch', $this->set($this->one, 1, ['theme' => 'dark'])['error']['type'], 'nothing is saved yet: only 0 is right');
        self::assertSame(0, $this->get($this->one)['version']);

        // devices A and B both read version 1; A saves first
        $this->set($this->one, 0, ['theme' => 'dark']);
        self::assertSame(2, $this->set($this->one, 1, ['theme' => 'light'])['response']['version']);
        $before = $this->get($this->one);
        foreach ([0, 1, 3] as $version) {
            $error = $this->set($this->one, $version, ['theme' => 'system'])['error'];
            self::assertSame('stateMismatch', $error['type'], "version $version");
            self::assertStringContainsString('another device', $error['description']);
        }
        self::assertSame('stateMismatch', $this->set($this->one, 1, ['theme' => 'light'])['error']['type'], 'the same settings from an old version too');
        self::assertSame($before, $this->get($this->one));

        // B reads again, and its save goes through
        self::assertSame(3, $this->set($this->one, $before['version'], ['theme' => 'system'])['response']['version']);
    }

    /** RIGHT-2: the document is found by the mailbox that signed in, whatever is sent. */
    public function testAMailboxReachesItsOwnDocumentOnly(): void
    {
        $this->set($this->one, 0, ['theme' => 'dark', 'imageSenders' => [self::CANARY]]);
        self::assertSame([0, []], [$this->get($this->two)['version'], $this->get($this->two)['settings']], 'another mailbox of the tenant');
        self::assertSame(1, $this->set($this->two, 0, ['theme' => 'light'])['response']['version'], 'and it saves its own');
        self::assertSame(1, $this->get($this->one)['version']);

        // no argument names a mailbox
        foreach (['mailbox', 'mailbox_id', 'id', 'accountId'] as $name) {
            $sent = json_encode([$name => $this->one->publicId], JSON_THROW_ON_ERROR);
            self::assertSame('invalidArguments', $this->answer($this->two, 'MailboxSettings/get', $sent)['error']['type'], $name);
            $sent = json_encode([$name => $this->one->publicId, 'version' => 1, 'settings' => ['theme' => 'light']], JSON_THROW_ON_ERROR);
            self::assertSame('invalidArguments', $this->answer($this->two, 'MailboxSettings/set', $sent)['error']['type'], $name);
        }

        // the address of one with the store ids of another, or of another tenant, is nobody
        $other = $this->tenant('Other tenant');
        $this->services->mailDirectory()->addDomain($other, 'other.example.com', Actor::system());
        $foreign = $this->mailbox($other, 'one@other.example.com');
        foreach ([[$this->one->address, $this->two->tenantStoreId, $this->two->storeId], [$this->two->address, $this->one->tenantStoreId, $this->one->storeId],
            [$this->one->address, $foreign->tenantStoreId, $this->one->storeId], [$foreign->address, $foreign->tenantStoreId, $this->one->storeId]] as [$address, $tenant, $store]) {
            foreach (['MailboxSettings/get' => '{}', 'MailboxSettings/set' => '{"version":1,"settings":{"theme":"light"}}'] as $method => $arguments) {
                $r = $this->send($address, $tenant, $store, $method, $arguments);
                self::assertSame([403, 'may_not_keep_settings'], [$r->status, $r->data()['code']], $r->body);
                self::assertStringNotContainsString(self::CANARY, $r->body);
            }
        }
        self::assertSame(['theme' => 'dark', 'imageSenders' => [self::CANARY]], $this->get($this->one)['settings']);
    }

    public function testOnlyALiveMailboxWithJmapAndTheServiceTokenGetsIn(): void
    {
        $refused = fn (Mailbox $m): int => $this->jmapCall($m, 'MailboxSettings/get', '{}')->status;
        self::assertSame(403, $refused($this->mailbox($this->tenant, 'imap@mail.example.com', ['imap', 'smtp'])), 'JMAP is off');
        self::assertSame(200, $refused($this->two));
        $this->services->mailboxService()->delete($this->operatorActor(), $this->tenant->publicId, $this->two->publicId);
        self::assertSame(403, $refused($this->two), 'deleted');
        self::assertSame(401, $this->send($this->one->address, $this->one->tenantStoreId, $this->one->storeId, 'MailboxSettings/get', '{}', str_repeat('x', 40))->status);
    }

    public function testWhatIsNotSettingsIsRefusedAndSaysWhere(): void
    {
        $this->set($this->one, 0, ['theme' => 'dark']);
        foreach ([
            '{"settings":{}}' => ['version'],
            '{"version":"1","settings":{}}' => ['version'],
            '{"version":-1,"settings":{}}' => ['version'],
            '{"version":1}' => ['settings'],
            '{"version":1,"settings":null}' => ['settings'],
            '{"version":1,"settings":[]}' => ['settings'],
            '{"version":1,"settings":{"password":"x"}}' => ['settings/password'],
            '{"version":1,"settings":{"theme":"dark","swipe":{"left":7},"linkedAccounts":[]}}' => ['settings/linkedAccounts', 'settings/swipe/left'],
            '{"version":1,"settings":{"' . str_repeat('k', 200) . '":1,"\u00e6":1}}' => ['settings'],
            '{"version":1,"settings":{"theme":' . str_repeat('[', 40) . str_repeat(']', 40) . '}}' => ['settings/theme'],
        ] as $arguments => $properties) {
            $error = $this->answer($this->one, 'MailboxSettings/set', $arguments)['error'];
            self::assertSame(['invalidArguments', $properties], [$error['type'], $error['properties']], $arguments);
            self::assertNotSame('', $error['description']);
        }
        self::assertSame([1, ['theme' => 'dark']], [$this->get($this->one)['version'], $this->get($this->one)['settings']]);
    }

    /** PAGE-3: the size is refused before the body is parsed, and a document over its limit by the document's rules. */
    public function testAnOversizedDocumentIsRefused(): void
    {
        $senders = array_fill(0, 1_000, str_repeat('a', 100));
        self::assertSame('tooLarge', $this->set($this->one, 0, ['imageSenders' => $senders])['error']['type']);
        // broken JSON over the limit: 413 and not 400, so it was not parsed
        self::assertSame(413, $this->jmapCall($this->one, 'MailboxSettings/set', str_repeat('[', InternalApi::MAX_SETTINGS_BODY))->status);
        self::assertSame(0, $this->get($this->one)['version']);

        // the largest document fits, also with every character escaped
        $fits = array_fill(0, 256, str_repeat('a', 252));
        self::assertLessThanOrEqual(MailboxSettingsRules::MAX_BYTES, strlen(MailboxSettingsRules::clean(['imageSenders' => $fits])));
        $escaped = str_replace('a', '\u0061', json_encode(['s' => $fits], JSON_THROW_ON_ERROR));
        $r = $this->answer($this->one, 'MailboxSettings/set', '{"version":0,"settings":{"imageSenders":' . substr($escaped, 5, -1) . '}}');
        self::assertSame(1, $r['response']['version'] ?? null, json_encode($r, JSON_THROW_ON_ERROR));
        self::assertSame($fits, $this->get($this->one)['settings']['imageSenders']);
    }

    /** DATA-4: a document holds addresses and search words; none is in the log or the audit, saved or refused. */
    public function testNothingOfADocumentIsLoggedOrAudited(): void
    {
        $audited = (int) $this->db->value('SELECT COUNT(*) FROM audit_events');
        $this->set($this->one, 0, ['imageSenders' => [self::CANARY]]);
        $this->set($this->one, 0, ['imageSenders' => [self::CANARY, self::CANARY]]);
        $this->set($this->one, 1, [self::CANARY => self::CANARY]);
        self::assertSame([self::CANARY], $this->get($this->one)['settings']['imageSenders']);
        self::assertSame($audited, (int) $this->db->value('SELECT COUNT(*) FROM audit_events'));
        rewind($this->log);
        self::assertStringNotContainsString(self::CANARY, (string) stream_get_contents($this->log));
    }
}
