<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\ConfigException;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Logger;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\MailDirectory;
use Mailkern\MailServer\Mailbox;
use Mailkern\Messages\MessageRules;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenancy\SendingPolicy;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Usage\UsageRecorder;

/**
 * The mail server's internal API (docs/MAILSERVER.md, section 1; openapi/internal.yaml; work item #416): only on its
 * own port, only with the service token, and every answer as the contract describes it. The Go client in
 * mailserver/internal/controlplane decodes the same example answers (testdata/*.json) that this test checks
 * against the contract, so both sides hold to one description.
 */
final class InternalApiTest extends AppTestCase
{
    use SendingFixtures;

    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string MAILBOX_PASSWORD = 'mailkern-mailbox-password';

    private OpenApi $spec;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $this->spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
    }

    /** @param array<string, string> $headers */
    private function internal(string $method, string $path, mixed $body = null, ?string $token = self::TOKEN, ?int $port = InternalApi::DEFAULT_PORT, array $headers = []): Response
    {
        $h = array_change_key_case($headers);
        if ($token !== null) {
            $h['authorization'] = 'Bearer ' . $token;
        }
        $raw = '';
        if ($body !== null) {
            $raw = is_string($body) ? $body : json_encode($body, JSON_THROW_ON_ERROR);
            $h['content-type'] ??= 'application/json';
        }
        // a query is split off as a real request has it (Request::fromGlobals)
        [$path, $qs] = array_pad(explode('?', $path, 2), 2, '');
        parse_str($qs, $query);
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $h, $query, $raw, [], [], '172.18.0.5', $port));
    }

    /** @return array{tenant: Tenant, mailbox: \Mailkern\MailServer\Mailbox} */
    private function setUpMailbox(string $tenantName = 'Mail tenant', string $domain = 'mail.example.com', string $local = 'one'): array
    {
        $tenant = $this->tenant($tenantName);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, $domain, Actor::system());
        $mailbox = $directory->addMailbox($tenant, "$local@$domain", self::MAILBOX_PASSWORD, Actor::system(), 5_000_000, null, ['imap', 'smtp']);
        return ['tenant' => $tenant, 'mailbox' => $mailbox];
    }

    private function assertMatches(string $operationId, int $status, string $body): void
    {
        $op = $this->spec->operation($operationId);
        self::assertArrayHasKey((string) $status, $op->responses, "$operationId does not describe $status");
        $errors = (new SchemaValidator())->errors(json_decode($body, false, 512, JSON_THROW_ON_ERROR), $op->responses[(string) $status] ?? []);
        self::assertSame([], $errors, "$operationId $status: " . json_encode($errors) . " $body");
    }

    public function testOnlyTheInternalPortServesItAndOnlyIt(): void
    {
        $this->setUpMailbox();
        $unknown = $this->http('GET', '/v1/nothing-here');
        foreach ([null, 8080] as $port) {
            $r = $this->internal('GET', '/internal/v1/domains/mail.example.com', port: $port);
            self::assertSame(404, $r->status, "port $port");
            self::assertSame($unknown->data()['code'], $r->data()['code']);
            self::assertSame(404, $this->internal('POST', '/internal/v1/auth', ['username' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'protocol' => 'imap'], port: $port)->status);
        }
        // the internal port serves nothing of the public API or the UI, but /healthz
        self::assertSame(404, $this->internal('GET', '/v1/me')->status);
        self::assertSame(404, $this->internal('GET', '/')->status);
        self::assertContains($this->internal('GET', '/healthz')->status, [200, 503]);
        // no public route is under /internal/, and the public document has no internal path
        foreach ($this->services->httpKernel()->router()->routes() as $route) {
            self::assertStringStartsNotWith('/internal/', $route['path']);
        }
        foreach (array_keys($this->services->openApi()->document()['paths']) as $path) {
            self::assertStringStartsNotWith('/internal/', (string) $path);
        }
    }

    public function testWithoutATokenTheInternalApiDoesNotExist(): void
    {
        $this->setUpMailbox();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => '']), $this->clock);
        self::assertNull($this->services->internalApi());
        self::assertSame(404, $this->internal('GET', '/internal/v1/domains/mail.example.com')->status);
    }

    public function testAShortTokenStopsTheStart(): void
    {
        $this->expectException(ConfigException::class);
        (new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => 'too-short']), $this->clock))->internalApi();
    }

    public function testEveryCallNeedsTheServiceToken(): void
    {
        $this->setUpMailbox();
        foreach ([null, '', 'mailkern-wrong-token-0123456789abcdef0123', self::TOKEN . 'x', substr(self::TOKEN, 0, -1)] as $token) {
            foreach ([['GET', '/internal/v1/domains/mail.example.com', null], ['GET', '/internal/v1/recipients/one@mail.example.com', null],
                ['POST', '/internal/v1/auth', ['username' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'protocol' => 'imap']]] as [$m, $p, $b]) {
                $r = $this->internal($m, $p, $b, $token);
                self::assertSame(401, $r->status, "$m $p with " . var_export($token, true));
                self::assertSame('Bearer', $r->headers['WWW-Authenticate'] ?? null);
                self::assertStringNotContainsString('mail.example.com', $r->body);
            }
        }
        // a bearer with spaces or a second token is not the token
        self::assertSame(401, $this->internal('GET', '/internal/v1/domains/mail.example.com', token: null, headers: ['Authorization' => 'Bearer ' . self::TOKEN . ' ' . self::TOKEN])->status);
    }

    public function testEveryOperationOfTheContractIsServedAndOnlyThose(): void
    {
        $served = array_map(static fn (array $r): string => $r['method'] . ' ' . $r['path'], $this->services->internalApi()?->router()->routes() ?? []);
        $described = array_map(static fn ($op): string => $op->method . ' ' . $op->path, array_values($this->spec->operations()));
        sort($served);
        sort($described);
        self::assertSame($described, $served);
        foreach ($this->spec->operations() as $op) {
            self::assertSame('service', $op->access);
            self::assertNull($op->mcpTool, "$op->id is no tool");
        }
    }

    public function testDomainLookup(): void
    {
        ['tenant' => $tenant] = $this->setUpMailbox();
        $r = $this->internal('GET', '/internal/v1/domains/MAIL.Example.com');
        self::assertSame(200, $r->status, $r->body);
        $this->assertMatches('internalDomain', 200, $r->body);
        self::assertSame(['domain' => 'mail.example.com', 'tenant_id' => $tenant->publicId, 'accepts_mail' => true], array_intersect_key($r->data(), array_flip(['domain', 'tenant_id', 'accepts_mail'])));
        self::assertSame('no-store', $r->headers['Cache-Control'] ?? null);

        foreach (['other.example.com', 'example.com', 'not a domain', str_repeat('a', 300) . '.example'] as $other) {
            $miss = $this->internal('GET', '/internal/v1/domains/' . rawurlencode($other));
            self::assertSame([404, 'not_local'], [$miss->status, $miss->data()['code']], $other);
            $this->assertMatches('internalDomain', 404, $miss->body);
        }

        // inbound off: not local
        $this->db->execute("UPDATE mail_domains SET inbound_enabled = 0 WHERE domain = 'mail.example.com'");
        self::assertSame(404, $this->internal('GET', '/internal/v1/domains/mail.example.com')->status);
        $this->db->execute("UPDATE mail_domains SET inbound_enabled = 1 WHERE domain = 'mail.example.com'");

        // a suspended tenant: still local, but it takes no mail now
        $this->db->execute("UPDATE tenants SET status = 'suspended' WHERE id = ?", [$tenant->id]);
        self::assertFalse($this->internal('GET', '/internal/v1/domains/mail.example.com')->data()['accepts_mail']);

        // a deleted tenant: not local
        $this->db->execute('UPDATE tenants SET deleted_at = NOW(3) WHERE id = ?', [$tenant->id]);
        self::assertSame(404, $this->internal('GET', '/internal/v1/domains/mail.example.com')->status);
    }

    public function testRecipientLookup(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $r = $this->internal('GET', '/internal/v1/recipients/' . rawurlencode('One@Mail.Example.com'));
        self::assertSame(200, $r->status, $r->body);
        $this->assertMatches('internalRecipient', 200, $r->body);
        $data = $r->data();
        self::assertSame('one@mail.example.com', $data['address']);
        self::assertSame($mailbox->publicId, $data['mailbox_id']);
        self::assertSame($mailbox->storeId, $data['store']['mailbox']);
        self::assertSame((string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]), $data['store']['tenant']);
        self::assertSame(['bytes' => 5_000_000, 'messages' => 0], $data['quota']);
        self::assertSame(['imap', 'smtp'], $data['protocols']);
        self::assertTrue($data['accepts_mail']);
        // #1695: the mailbox's own address and how it was found
        self::assertSame(['one@mail.example.com', 'mailbox'], [$data['mailbox_address'], $data['via']]);

        $unknown =$this->internal('GET', '/internal/v1/recipients/nobody@mail.example.com');
        self::assertSame([404, 'unknown_recipient'], [$unknown->status, $unknown->data()['code']]);
        $this->assertMatches('internalRecipient', 404, $unknown->body);
        foreach (['one@other.example.com', 'one', '@mail.example.com.', 'one@[192.0.2.1]'] as $notLocal) {
            $r = $this->internal('GET', '/internal/v1/recipients/' . rawurlencode($notLocal));
            self::assertSame([404, 'not_local'], [$r->status, $r->data()['code']], $notLocal);
        }

        // a deleted mailbox is unknown; its domain stays local
        $this->db->execute('UPDATE mailboxes SET deleted_at = NOW(3) WHERE id = ?', [$mailbox->id]);
        self::assertSame('unknown_recipient', $this->internal('GET', '/internal/v1/recipients/one@mail.example.com')->data()['code']);
    }

    /** M5.2: mail to an alias lands in its mailbox's store; the answer is about the alias, as mk-mail checks. */
    public function testAnAliasIsDeliveredIntoItsMailboxButNeverLogsIn(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $this->services->mailDirectory()->addDomain($tenant, 'second.example.org', Actor::system());
        $this->services->mailboxService()->update($this->operatorActor(), $tenant->publicId, $mailbox->publicId, 1, ['aliases' => ['Hello@mail.example.com', 'one@second.example.org']]);

        $r = $this->internal('GET', '/internal/v1/recipients/' . rawurlencode('HELLO@mail.example.com'));
        self::assertSame(200, $r->status, $r->body);
        $this->assertMatches('internalRecipient', 200, $r->body);
        $data = $r->data();
        self::assertSame('hello@mail.example.com', $data['address']);
        self::assertSame([$mailbox->publicId, $mailbox->storeId, ['bytes' => 5_000_000, 'messages' => 0], ['imap', 'smtp']], [$data['mailbox_id'], $data['store']['mailbox'], $data['quota'], $data['protocols']]);
        // #1695: Delivered-To names the mailbox, X-Original-To the alias
        self::assertSame(['one@mail.example.com', 'alias'], [$data['mailbox_address'], $data['via']]);
        $other = $this->internal('GET', '/internal/v1/recipients/one@second.example.org')->data();
        self::assertSame(['one@second.example.org', 'one@mail.example.com', 'alias'], [$other['address'], $other['mailbox_address'], $other['via']]);
        // a login's mailbox answer is about the mailbox itself
        $own = $this->internal('POST', '/internal/v1/auth', ['username' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'protocol' => 'imap']);
        self::assertSame(['one@mail.example.com', 'mailbox'], [$own->data()['mailbox_address'] ?? null, $own->data()['via'] ?? null], $own->body);

        // an alias is never a login name, not even with the mailbox's own password
        $login = $this->internal('POST', '/internal/v1/auth', ['username' => 'hello@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'protocol' => 'imap']);
        self::assertSame(401, $login->status);

        // the alias's own domain deleted: not local any more; the mailbox's own address still receives
        $this->db->execute("UPDATE mail_domains SET deleted_at = NOW(3) WHERE domain = 'second.example.org'");
        self::assertSame('not_local', $this->internal('GET', '/internal/v1/recipients/one@second.example.org')->data()['code']);
        self::assertSame(200, $this->internal('GET', '/internal/v1/recipients/one@mail.example.com')->status);

        // the mailbox deleted: its alias is unknown too
        $this->db->execute('UPDATE mailboxes SET deleted_at = NOW(3) WHERE id = ?', [$mailbox->id]);
        self::assertSame('unknown_recipient', $this->internal('GET', '/internal/v1/recipients/hello@mail.example.com')->data()['code']);
    }

    /**
     * #780: a tenant's directory, for an extension's address book, finds that tenant's mailboxes by address or alias and
     * never another tenant's; deleted mailboxes are left out, LIKE's wildcards are plain text, and limit counts.
     */
    public function testTenantDirectory(): void
    {
        ['tenant' => $tenant, 'mailbox' => $one] = $this->setUpMailbox();
        $dir = $this->services->mailDirectory();
        $dir->addMailbox($tenant, 'two@mail.example.com', self::MAILBOX_PASSWORD, Actor::system(), 5_000_000, null, ['imap']);
        $dir->addMailbox($tenant, 'gone@mail.example.com', self::MAILBOX_PASSWORD, Actor::system(), 5_000_000, null, ['imap']);
        $this->db->execute("UPDATE mailboxes SET deleted_at = NOW(3) WHERE address = 'gone@mail.example.com'");
        $this->services->mailboxService()->update($this->operatorActor(), $tenant->publicId, $one->publicId, 1, ['aliases' => ['hello@mail.example.com']]);
        ['tenant' => $other] = $this->setUpMailbox('Other tenant', 'other.example.org', 'one');

        $get = fn (string $tenantId, string $q, string $extra = ''): Response => $this->internal('GET', '/internal/v1/tenants/' . $tenantId . '/directory?q=' . rawurlencode($q) . $extra);
        $r = $get($tenant->publicId, 'MAIL.example');
        self::assertSame(200, $r->status, $r->body);
        $this->assertMatches('internalDirectory', 200, $r->body);
        self::assertSame([
            ['address' => 'one@mail.example.com', 'aliases' => ['hello@mail.example.com']],
            ['address' => 'two@mail.example.com', 'aliases' => []],
        ], $r->data()['entries']);
        // by an alias; and the other tenant's mailbox of the same local part is never found
        self::assertSame(['one@mail.example.com'], array_column($get($tenant->publicId, 'hello')->data()['entries'], 'address'));
        self::assertSame(['one@mail.example.com', 'two@mail.example.com'], array_column($get($tenant->publicId, 'o')->data()['entries'], 'address'));
        self::assertSame(['one@other.example.org'], array_column($get($other->publicId, 'one')->data()['entries'], 'address'));
        // LIKE's wildcards are text; limit counts; an unknown tenant has nobody
        self::assertSame([], $get($tenant->publicId, '%')->data()['entries']);
        self::assertSame([], $get($tenant->publicId, '_ne')->data()['entries']);
        self::assertSame(['one@mail.example.com'], array_column($get($tenant->publicId, 'mail', '&limit=1')->data()['entries'], 'address'));
        self::assertSame([], $get('tnt_00000000000000000000000000', 'one')->data()['entries']);
        // a missing or bad query is refused
        self::assertSame(422, $this->internal('GET', '/internal/v1/tenants/' . $tenant->publicId . '/directory')->status);
        self::assertSame(422, $get($tenant->publicId, 'one', '&limit=101')->status);
    }

    /** M5.2: an app password logs in like the mailbox's own password, with one hash checked; revoked, it is refused. */
    public function testAnAppPasswordLogsInLikeTheMailboxPassword(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $other = $this->services->mailDirectory()->addMailbox($tenant, 'two@mail.example.com', self::MAILBOX_PASSWORD, Actor::system());
        $service = $this->services->mailboxAppPasswordService();
        $phone = $service->create($this->operatorActor(), $tenant->publicId, $mailbox->publicId, ['name' => 'Phone']);
        $laptop = $service->create($this->operatorActor(), $tenant->publicId, $mailbox->publicId, ['name' => 'Laptop']);
        $login = fn (string $user, string $password, string $protocol = 'imap'): Response => $this->internal('POST', '/internal/v1/auth', ['username' => $user, 'password' => $password, 'protocol' => $protocol]);

        $ok = $login('one@mail.example.com', $phone['password']);
        self::assertSame(200, $ok->status, $ok->body);
        $this->assertMatches('internalAuth', 200, $ok->body);
        self::assertSame($mailbox->storeId, $ok->data()['store']['mailbox']);
        self::assertSame(200, $login('one@mail.example.com', $laptop['password'])->status);
        self::assertSame(200, $login('one@mail.example.com', self::MAILBOX_PASSWORD)->status, 'the own password still works');

        // last used: written on the first login, then at most once an hour
        $lastUsed = fn (): ?string => $this->db->value('SELECT last_used_at FROM mailbox_app_passwords WHERE public_id = ?', [$phone['app_password']->publicId]);
        $first = $lastUsed();
        self::assertNotNull($first);
        $this->clock->advance('PT30M');
        $login('one@mail.example.com', $phone['password']);
        self::assertSame($first, $lastUsed());
        $this->clock->advance('PT31M');
        $login('one@mail.example.com', $phone['password']);
        self::assertNotSame($first, $lastUsed());

        // wrong: another mailbox's address with it, or the right selector with a wrong rest
        $wrongRest = substr($phone['password'], 0, 5) . 'aaaa-bbbb-cccc-dddd';
        foreach ([['two@mail.example.com', $phone['password']], ['one@mail.example.com', $wrongRest]] as [$user, $password]) {
            self::assertSame(401, $login($user, $password)->status, $user);
        }
        self::assertSame(200, $login('two@mail.example.com', self::MAILBOX_PASSWORD)->status, $other->address);

        // the mailbox's rules hold for its app passwords: protocols, pause
        self::assertSame([403, 'protocol_not_allowed'], [$login('one@mail.example.com', $phone['password'], 'pop3')->status, $login('one@mail.example.com', $phone['password'], 'pop3')->data()['code']]);
        $this->db->execute("UPDATE mailboxes SET state = 'paused' WHERE id = ?", [$mailbox->id]);
        self::assertSame('mailbox_paused', $login('one@mail.example.com', $phone['password'])->data()['code']);
        $this->db->execute("UPDATE mailboxes SET state = 'active' WHERE id = ?", [$mailbox->id]);

        // revoked: refused; the other app password keeps working
        $service->delete($this->operatorActor(), $tenant->publicId, $mailbox->publicId, $phone['app_password']->publicId);
        self::assertSame(401, $login('one@mail.example.com', $phone['password'])->status);
        self::assertSame(200, $login('one@mail.example.com', $laptop['password'])->status);

        // only a hash is stored; the selector is the password's first group
        $row = $this->db->row('SELECT selector, password_hash FROM mailbox_app_passwords WHERE public_id = ?', [$laptop['app_password']->publicId]);
        self::assertSame(substr($laptop['password'], 0, 4), $row['selector'] ?? null);
        self::assertStringStartsWith('$argon2id$', (string) $row['password_hash']);
        self::assertStringNotContainsString(substr($laptop['password'], 5), (string) $this->db->value('SELECT GROUP_CONCAT(detail) FROM audit_events'));
    }

    /**
     * #2268, the mailbox over MCP: with app_password_only an app password opens its own mailbox and nothing else does,
     * not the mailbox's own password (also one in an app password's form) and not an API key.
     */
    public function testAnAppPasswordOnlyLogin(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $directory = $this->services->mailDirectory();
        $generated = 'abcd-efgh-jkmn-pqrs-tuvw';
        self::assertSame(1, preg_match(\Mailkern\Auth\InitialPassword::PATTERN, $generated), 'an own password in the form of an app password');
        $directory->addMailbox($tenant, 'two@mail.example.com', $generated, Actor::system(), 5_000_000, null, ['imap', 'smtp']);
        $service = $this->services->mailboxAppPasswordService();
        $made = $service->create($this->operatorActor(), $tenant->publicId, $mailbox->publicId, ['name' => 'Assistant']);
        $login = fn (string $user, string $password, mixed $only = true, string $protocol = 'imap'): Response => $this->internal('POST', '/internal/v1/auth', ['username' => $user, 'password' => $password, 'protocol' => $protocol, 'app_password_only' => $only]);

        $ok = $login('one@mail.example.com', $made['password']);
        self::assertSame(200, $ok->status, $ok->body);
        $this->assertMatches('internalAuth', 200, $ok->body);
        self::assertSame($mailbox->storeId, $ok->data()['store']['mailbox']);

        $wrong = $login('one@mail.example.com', 'mailkern-not-the-password');
        self::assertSame(401, $wrong->status);
        foreach ([['one@mail.example.com', self::MAILBOX_PASSWORD], ['two@mail.example.com', $generated], ['two@mail.example.com', $made['password']]] as [$user, $password]) {
            $r = $login($user, $password);
            self::assertSame([401, $wrong->body], [$r->status, $r->body], $user);
        }
        // the same logins without the field, or with it false, are as they were
        self::assertSame(200, $login('one@mail.example.com', self::MAILBOX_PASSWORD, false)->status);
        self::assertSame(200, $login('two@mail.example.com', $generated, false)->status);
        self::assertSame(422, $login('one@mail.example.com', $made['password'], 'yes')->status);

        // an API key opens submission, never this
        $key = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp')['secret'];
        self::assertSame(200, $login('anyone', $key, false, 'smtp')->status);
        self::assertSame(401, $login('anyone', $key, true, 'smtp')->status);

        // the mailbox's rules hold, and a revoked app password is refused
        self::assertSame('protocol_not_allowed', $login('one@mail.example.com', $made['password'], true, 'pop3')->data()['code']);
        $service->delete($this->operatorActor(), $tenant->publicId, $mailbox->publicId, $made['app_password']->publicId);
        self::assertSame(401, $login('one@mail.example.com', $made['password'])->status);
    }

    public function testLogin(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $ok = $this->internal('POST', '/internal/v1/auth', ['username' => 'ONE@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'protocol' => 'imap', 'remote_ip' => '192.0.2.7']);
        self::assertSame(200, $ok->status, $ok->body);
        $this->assertMatches('internalAuth', 200, $ok->body);
        self::assertSame($mailbox->storeId, $ok->data()['store']['mailbox']);

        // a wrong password and an unknown address get the same answer
        $wrong = $this->internal('POST', '/internal/v1/auth', ['username' => 'one@mail.example.com', 'password' => 'mailkern-not-the-password', 'protocol' => 'imap']);
        $nobody = $this->internal('POST', '/internal/v1/auth', ['username' => 'nobody@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'protocol' => 'imap']);
        self::assertSame(401, $wrong->status);
        self::assertSame($wrong->body, $nobody->body);
        $this->assertMatches('internalAuth', 401, $wrong->body);

        // only the right password learns that the protocol is not allowed
        $pop = $this->internal('POST', '/internal/v1/auth', ['username' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'protocol' => 'pop3']);
        self::assertSame([403, 'protocol_not_allowed'], [$pop->status, $pop->data()['code']]);
        self::assertSame(401, $this->internal('POST', '/internal/v1/auth', ['username' => 'one@mail.example.com', 'password' => 'mailkern-not-the-password', 'protocol' => 'pop3'])->status);

        // CalDAV is a protocol of its own (M7.5c): off for this mailbox, on by default for a new one
        $cal = $this->internal('POST', '/internal/v1/auth', ['username' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'protocol' => 'caldav']);
        self::assertSame([403, 'protocol_not_allowed'], [$cal->status, $cal->data()['code']]);
        $this->services->mailDirectory()->addMailbox($tenant, 'cal@mail.example.com', self::MAILBOX_PASSWORD, Actor::system(), 5_000_000, null, null);
        $cal = $this->internal('POST', '/internal/v1/auth', ['username' => 'cal@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'protocol' => 'caldav']);
        self::assertSame(200, $cal->status, $cal->body);
        $this->assertMatches('internalAuth', 200, $cal->body);
        self::assertContains('caldav', $cal->data()['protocols']);

        $this->db->execute("UPDATE mailboxes SET state = 'paused' WHERE id = ?", [$mailbox->id]);
        self::assertSame('mailbox_paused', $this->internal('POST', '/internal/v1/auth', ['username' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'protocol' => 'imap'])->data()['code']);
        $this->db->execute("UPDATE mailboxes SET state = 'active' WHERE id = ?", [$mailbox->id]);
        $this->db->execute("UPDATE tenants SET status = 'suspended' WHERE id = ?", [$mailbox->tenantId]);
        self::assertSame('tenant_suspended', $this->internal('POST', '/internal/v1/auth', ['username' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'protocol' => 'imap'])->data()['code']);

        // the stored value is an Argon2id hash, never the password
        $hash = (string) $this->db->value('SELECT password_hash FROM mailboxes WHERE id = ?', [$mailbox->id]);
        self::assertStringStartsWith('$argon2id$', $hash);
        self::assertStringNotContainsString(self::MAILBOX_PASSWORD, $hash);
    }

    /**
     * M2.8: on submission (smtp) an API key with smtp:send logs in with any username, as it did on Haraka. A key
     * without the scope learns so; a deleted key or one that is no key is the same 401 as a wrong password; the
     * other protocols never take a key.
     */
    public function testAnApiKeyLogsInOnSubmissionOnly(): void
    {
        $tenant = $this->tenant('Key tenant');
        $smtp = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');
        $writer = $this->key($tenant, [Scope::MESSAGES_WRITE], 'mailkern-writer');
        $login = fn (string $password, string $protocol = 'smtp'): Response => $this->internal('POST', '/internal/v1/auth', ['username' => 'apikey', 'password' => $password, 'protocol' => $protocol, 'remote_ip' => '192.0.2.7']);

        $ok = $login($smtp['secret']);
        self::assertSame(200, $ok->status, $ok->body);
        $this->assertMatches('internalAuth', 200, $ok->body);
        self::assertSame(['api_key_id' => $smtp['id'], 'tenant_id' => $tenant->publicId, 'domains' => null, 'virus_policy' => ['scan' => 'on', 'action' => 'reject', 'unscanned' => 'defer', 'outbound' => 'on']], $ok->data());
        self::assertStringNotContainsString($smtp['secret'], $ok->body);

        // restricted to domains: the live ones, lower case
        $this->readyToSend($tenant);
        $domain = (string) $this->db->value('SELECT public_id FROM sending_domains WHERE tenant_id = ?', [$tenant->id]);
        $this->services->apiKeyService()->update($this->operatorActor(), $tenant->publicId, $smtp['id'], 1, ['domains' => [$domain]]);
        self::assertSame(['news-published.example'], $login($smtp['secret'])->data()['domains']);

        $noScope = $login($writer['secret']);
        self::assertSame([403, 'missing_scope'], [$noScope->status, $noScope->data()['code']]);
        $this->assertMatches('internalAuth', 403, $noScope->body);
        foreach (['imap', 'pop3', 'jmap', 'caldav', 'devsync'] as $protocol) {
            self::assertSame(401, $login($smtp['secret'], $protocol)->status, $protocol);
        }
        $madeUp = $login('mk_' . str_repeat('ab', 24));
        self::assertSame(401, $madeUp->status);
        self::assertSame($madeUp->body, $login('not-a-key')->body);

        $this->services->apiKeyService()->delete($this->operatorActor(), $tenant->publicId, $smtp['id']);
        self::assertSame(401, $login($smtp['secret'])->status);
    }

    /**
     * M2.8: a message an API key submitted goes through smtp.submit's path as the key, idempotent on the trace id,
     * while the key is live and holds smtp:send.
     */
    public function testOutboundForAnApiKey(): void
    {
        $tenant = $this->tenant('Key outbound tenant');
        $this->readyToSend($tenant);
        $smtp = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');
        $writer = $this->key($tenant, [Scope::MESSAGES_WRITE], 'mailkern-writer');
        $message = "From: news@news-published.example\r\nTo: friend@example.net\r\nSubject: mailkern key outbound\r\n\r\nmailkern-body-text\r\n";
        $send = fn (array $headers): Response => $this->outbound($message, $headers + ['Mailkern-Api-Key' => $smtp['id'], 'Mailkern-Mail-From' => 'news@news-published.example', 'Mailkern-Rcpt-To' => 'friend@example.net']);

        $r = $this->internal('POST', '/internal/v1/outbound', $message, headers: [
            'Content-Type' => 'message/rfc822', 'Mailkern-Api-Key' => $smtp['id'], 'Mailkern-Mail-From' => 'news@news-published.example',
            'Mailkern-Rcpt-To' => 'friend@example.net', 'Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1',
        ]);
        self::assertSame(201, $r->status, $r->body);
        $this->assertMatches('internalOutbound', 201, $r->body);
        self::assertSame([['to' => 'friend@example.net', 'state' => 'queued']], $r->data()['recipients']);
        self::assertSame(['api_key'], array_map('strval', $this->db->column('SELECT created_by_type FROM messages WHERE tenant_id = ?', [$tenant->id])));
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'messages.submitted'"), true);
        self::assertSame('smtp', $detail['kind']);

        // the same trace id again stores nothing new
        $again = $this->internal('POST', '/internal/v1/outbound', $message, headers: [
            'Content-Type' => 'message/rfc822', 'Mailkern-Api-Key' => $smtp['id'], 'Mailkern-Mail-From' => 'news@news-published.example',
            'Mailkern-Rcpt-To' => 'friend@example.net', 'Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1',
        ]);
        self::assertSame([201, $r->data()['submission_id'], false], [$again->status, $again->data()['submission_id'], $again->data()['created']]);

        // refusals: a key and an account at once, a key without the scope, an unknown or deleted key, a domain the
        // tenant does not send from
        self::assertSame([400, 'bad_envelope'], [($b = $send([]))->status, $b->data()['code']]);
        $cases = [
            'no scope' => [['Mailkern-Api-Key' => $writer['id']], 403, 'sender_not_allowed'],
            'unknown' => [['Mailkern-Api-Key' => 'key_01J00000000000000000000000'], 403, 'sender_not_allowed'],
            'not an id' => [['Mailkern-Api-Key' => 'mailkern-not-a-key-id'], 403, 'sender_not_allowed'],
            'another domain' => [['Mailkern-Mail-From' => 'news@unknown.example'], 422, 'validation_failed'],
        ];
        foreach ($cases as $name => [$headers, $status, $code]) {
            $no = $this->internal('POST', '/internal/v1/outbound', $message, headers: $headers + [
                'Content-Type' => 'message/rfc822', 'Mailkern-Api-Key' => $smtp['id'], 'Mailkern-Mail-From' => 'news@news-published.example',
                'Mailkern-Rcpt-To' => 'friend@example.net', 'Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2',
            ]);
            self::assertSame([$status, $code], [$no->status, $no->data()['code'] ?? null], "$name: $no->body");
            $this->assertMatches('internalOutbound', $status, $no->body);
        }
        $this->services->apiKeyService()->delete($this->operatorActor(), $tenant->publicId, $smtp['id']);
        $gone = $this->internal('POST', '/internal/v1/outbound', $message, headers: [
            'Content-Type' => 'message/rfc822', 'Mailkern-Api-Key' => $smtp['id'], 'Mailkern-Mail-From' => 'news@news-published.example',
            'Mailkern-Rcpt-To' => 'friend@example.net', 'Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.3',
        ]);
        self::assertSame([403, 'sender_not_allowed'], [$gone->status, $gone->data()['code']]);
    }

    public function testBadLoginBodiesAreRefusedWithoutEchoingThem(): void
    {
        $this->setUpMailbox();
        $secret = 'mailkern-secret-' . str_repeat('s', 1100);
        foreach ([
            [['username' => 'one@mail.example.com', 'password' => $secret, 'protocol' => 'imap'], 422],
            [['username' => 'one@mail.example.com', 'password' => 'mailkern-secret-x', 'protocol' => 'smtp-relay'], 422],
            [['username' => 'one@mail.example.com', 'password' => 'mailkern-secret-x', 'protocol' => 'imap', 'extra' => 'mailkern-secret-x'], 422],
            [['username' => 'one@mail.example.com', 'password' => ['mailkern-secret-x'], 'protocol' => 'imap'], 422],
            ['{"username": "one@mail.example.com", "password": "mailkern-secret-x"', 400],
            [str_repeat(' ', InternalApi::MAX_BODY + 1), 413],
        ] as $i => [$body, $status]) {
            $r = $this->internal('POST', '/internal/v1/auth', $body);
            self::assertSame($status, $r->status, "case $i: $r->body");
            self::assertStringNotContainsString('mailkern-secret', $r->body, "case $i");
        }
        $r = $this->internal('POST', '/internal/v1/auth', 'username=one', headers: ['Content-Type' => 'application/x-www-form-urlencoded']);
        self::assertSame(415, $r->status);
    }

    /** The example answers the Go client is tested with hold to this contract. */
    public function testTheGoClientsExampleAnswersMatchTheContract(): void
    {
        $dir = dirname(__DIR__, 2) . '/mailserver/internal/controlplane/testdata';
        $cases = [
            'mailbox.json' => ['internalRecipient', 200],
            'auth-ok.json' => ['internalAuth', 200],
            'auth-key.json' => ['internalAuth', 200],
            'domain.json' => ['internalDomain', 200],
            'unknown-recipient.json' => ['internalRecipient', 404],
            'not-local.json' => ['internalDomain', 404],
            'unauthenticated.json' => ['internalAuth', 401],
            'dkim-keys.json' => ['internalDkimKeys', 200],
            'outbound.json' => ['internalOutbound', 201],
            'reports.json' => ['internalReports', 200],
            'trace-events-result.json' => ['internalTraceEvents', 200],
            'inbound-report-result.json' => ['internalInboundReports', 200],
            'web-signin.json' => ['internalWebSignIn', 201],
            'web-session.json' => ['internalWebSessionCheck', 200],
            'web-app-passwords.json' => ['internalWebAppPasswords', 200],
            'directory.json' => ['internalDirectory', 200],
            'principals.json' => ['internalPrincipals', 200],
            'retention.json' => ['internalRetention', 200],
            'changes.json' => ['internalChanges', 200],
        ];
        foreach ($cases as $file => [$op, $status]) {
            self::assertFileExists("$dir/$file");
            $this->assertMatches($op, $status, (string) file_get_contents("$dir/$file"));
        }
        // the body mk-mail posts for a report (M6.5) holds to the request schema
        $body = json_decode((string) file_get_contents("$dir/inbound-report.json"), false, 16, JSON_THROW_ON_ERROR);
        $schema = $this->spec->operation('internalInboundReports')->requestSchema ?? [];
        self::assertSame([], (new SchemaValidator())->errors($body, $schema));
        // and the server's real answer has the same keys as the example
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $real = $this->internal('GET', '/internal/v1/recipients/' . $mailbox->address)->data();
        $example = json_decode((string) file_get_contents("$dir/mailbox.json"), true, 16, JSON_THROW_ON_ERROR);
        self::assertSame(array_keys($example), array_keys($real));
    }

    /**
     * M8.2b: the principals of sharing, asked by the tenant's mail store id. Only that tenant's live mailboxes in live
     * domains, the shared ones with their live members; a member taken off, a deleted member and a deleted shared
     * mailbox show at once (mk-mail's cache is the only delay); another tenant's store answers about that tenant only;
     * an unknown store is 404 unknown_store. A shared mailbox receives mail but never logs in, and costs a login what
     * an unknown address costs.
     */
    public function testPrincipalsOfATenantsStore(): void
    {
        ['tenant' => $tenant, 'mailbox' => $one] = $this->setUpMailbox();
        $actor = $this->operatorActor();
        $two = $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => 'two@mail.example.com', 'password' => self::MAILBOX_PASSWORD]);
        $shared = $this->services->sharedMailboxService()->create($actor, $tenant->publicId, ['address' => 'team@mail.example.com', 'members' => ['two@mail.example.com', 'one@mail.example.com']]);
        ['tenant' => $other] = $this->setUpMailbox('Other tenant', 'other.example.net');
        $store = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]);
        $otherStore = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$other->id]);
        $storeOf = fn (string $publicId): string => (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$publicId]);
        $ask = fn (string $s): Response => $this->internal('GET', "/internal/v1/stores/$s/principals");

        $answer = $ask($store);
        self::assertSame(200, $answer->status, $answer->body);
        $this->assertMatches('internalPrincipals', 200, $answer->body);
        self::assertSame([
            'tenant_id' => $tenant->publicId,
            'principals' => [
                ['address' => 'one@mail.example.com', 'mailbox' => $storeOf($one->publicId), 'shared' => false, 'members' => []],
                ['address' => 'team@mail.example.com', 'mailbox' => $storeOf($shared->publicId), 'shared' => true, 'members' => ['one@mail.example.com', 'two@mail.example.com']],
                ['address' => 'two@mail.example.com', 'mailbox' => $storeOf($two->publicId), 'shared' => false, 'members' => []],
            ],
        ], $answer->data());
        self::assertSame(['other.example.net'], array_values(array_unique(array_map(static fn (array $p): string => explode('@', $p['address'])[1], $ask($otherStore)->data()['principals']))));

        // A shared mailbox receives mail; it never logs in, whatever is sent as its password.
        $recipient = $this->internal('GET', '/internal/v1/recipients/team@mail.example.com');
        self::assertSame([200, []], [$recipient->status, $recipient->data()['protocols']], $recipient->body);
        $login = $this->internal('POST', '/internal/v1/auth', ['username' => 'team@mail.example.com', 'password' => '!', 'protocol' => 'imap']);
        self::assertSame(401, $login->status, $login->body);

        // A member taken off, a member deleted, the shared mailbox deleted: each shows in the next answer.
        $this->services->sharedMailboxService()->removeMember($actor, $tenant->publicId, $shared->publicId, 'one@mail.example.com');
        self::assertSame(['two@mail.example.com'], $ask($store)->data()['principals'][1]['members']);
        $this->services->mailboxService()->delete($actor, $tenant->publicId, $two->publicId);
        self::assertSame([], $ask($store)->data()['principals'][1]['members']);
        self::assertNotContains('two@mail.example.com', array_column($ask($store)->data()['principals'], 'address'));
        $this->services->mailboxService()->restore($actor, $tenant->publicId, $two->publicId);
        self::assertSame(['two@mail.example.com'], $ask($store)->data()['principals'][1]['members'], 'a restored member is one again');
        $this->services->sharedMailboxService()->delete($actor, $tenant->publicId, $shared->publicId);
        self::assertSame(['one@mail.example.com', 'two@mail.example.com'], array_column($ask($store)->data()['principals'], 'address'));

        foreach (['33333333-3333-4333-8333-333333333333', 'NOT-A-STORE'] as $unknown) {
            $none = $ask($unknown);
            self::assertSame([404, 'unknown_store'], [$none->status, $none->data()['code'] ?? null], $none->body);
            $this->assertMatches('internalPrincipals', 404, $none->body);
        }
        self::assertSame(401, $this->internal('GET', "/internal/v1/stores/$store/principals", token: null)->status);
    }

    /**
     * M8.3: the retention policy and litigation holds, asked by the tenant's mail store id. The days that apply (the
     * defaults, the tenant's own, a child's parent's); the mailboxes on hold by store id, a shared one and a deleted
     * one included; a tenant-wide hold as hold true; another tenant's holds never in the answer; an unknown store 404.
     */
    public function testRetentionOfATenantsStore(): void
    {
        ['tenant' => $tenant, 'mailbox' => $one] = $this->setUpMailbox();
        $actor = $this->operatorActor();
        $two = $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => 'two@mail.example.com', 'password' => self::MAILBOX_PASSWORD]);
        $shared = $this->services->sharedMailboxService()->create($actor, $tenant->publicId, ['address' => 'team@mail.example.com']);
        ['tenant' => $other, 'mailbox' => $theirs] = $this->setUpMailbox('Other tenant', 'other.example.net');
        $store = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]);
        $storeOf = fn (string $publicId): string => (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$publicId]);
        $ask = fn (string $s): Response => $this->internal('GET', "/internal/v1/stores/$s/retention");
        $hold = ['litigation_hold' => ['on' => true, 'reason' => 'Matter 2026-7']];

        $answer = $ask($store);
        self::assertSame(200, $answer->status, $answer->body);
        $this->assertMatches('internalRetention', 200, $answer->body);
        self::assertSame(['tenant_id' => $tenant->publicId, 'trash_days' => 30, 'junk_days' => 30, 'mail_days' => 0, 'hold' => false, 'held_mailboxes' => []], $answer->data());

        $this->services->mailboxService()->update($actor, $tenant->publicId, $two->publicId, $two->version, $hold);
        $this->services->sharedMailboxService()->update($actor, $tenant->publicId, $shared->publicId, $shared->version, $hold);
        $this->services->mailboxService()->update($actor, $other->publicId, $theirs->publicId, 1, $hold);
        $this->services->mailboxService()->delete($actor, $tenant->publicId, $two->publicId);
        $now = $this->services->tenantService()->get($actor, $tenant->publicId);
        $this->services->tenantService()->update($actor, $tenant->publicId, $now->version, ['retention' => ['mail_trash_days' => 7, 'mail_days' => 3650]]);
        $held = [$storeOf($two->publicId), $storeOf($shared->publicId)];
        sort($held);
        $answer = $ask($store);
        $this->assertMatches('internalRetention', 200, $answer->body);
        self::assertSame(['tenant_id' => $tenant->publicId, 'trash_days' => 7, 'junk_days' => 30, 'mail_days' => 3650, 'hold' => false, 'held_mailboxes' => $held], $answer->data(), 'a deleted mailbox stays on hold; another tenant\'s hold is not here');
        self::assertNotContains($storeOf($one->publicId), $answer->data()['held_mailboxes']);

        $now = $this->services->tenantService()->get($actor, $tenant->publicId);
        $this->services->tenantService()->update($actor, $tenant->publicId, $now->version, $hold);
        self::assertSame([true, []], [$ask($store)->data()['hold'], $ask($store)->data()['held_mailboxes']], 'every mailbox');

        foreach (['33333333-3333-4333-8333-333333333333', 'NOT-A-STORE'] as $unknown) {
            $none = $ask($unknown);
            self::assertSame([404, 'unknown_store'], [$none->status, $none->data()['code'] ?? null], $none->body);
            $this->assertMatches('internalRetention', 404, $none->body);
        }
        self::assertSame(401, $this->internal('GET', "/internal/v1/stores/$store/retention", token: null)->status);
    }

    /**
     * M6.5: a report mk-mail read from a mailbox's mail is kept once, about the tenant's own domain only; a body out
     * of its form is refused as a whole, and every answer holds to the contract.
     */
    public function testInboundReports(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox('Mail tenant', 'example.com');
        $dir = dirname(__DIR__, 2) . '/mailserver/internal/controlplane/testdata';
        $body = json_decode((string) file_get_contents("$dir/inbound-report.json"), true, 16, JSON_THROW_ON_ERROR);
        $body['tenant'] = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]);
        $body['mailbox'] = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$mailbox->publicId]);
        $post = fn (mixed $b, array $headers = []): Response => $this->internal('POST', '/internal/v1/inbound-reports', $b, headers: $headers);

        $kept = $post($body);
        self::assertSame(200, $kept->status, $kept->body);
        $this->assertMatches('internalInboundReports', 200, $kept->body);
        self::assertSame(['kept' => true, 'reason' => null], $kept->data());
        $row = $this->db->row('SELECT * FROM mail_inbound_reports WHERE tenant_id = ?', [$tenant->id]);
        self::assertNotNull($row);
        self::assertSame(['dmarc', 'receiver.example', 'example.com', 12, 10, 2, '2026-12-07 00:00:00'], [$row['kind'], $row['org_name'], $row['policy_domain'], (int) $row['messages'], (int) $row['passed'], (int) $row['failed'], (string) $row['begin_at']]);

        // the same report again (a second mailbox, or a repeated post) is one row
        self::assertSame(['kept' => false, 'reason' => 'repeat'], $post($body)->data());
        // about another domain: not kept
        $other = $body;
        $other['report']['domain'] = 'someone-else.example';
        $other['report']['report_id'] = 'r-other';
        self::assertSame(['kept' => false, 'reason' => 'not_own_domain'], $post($other)->data());
        // an unknown mailbox
        $gone = $body;
        $gone['mailbox'] = '99999999-9999-4999-8999-999999999999';
        self::assertSame(['kept' => false, 'reason' => 'unknown_mailbox'], $post($gone)->data());
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mail_inbound_reports'));

        // out of its form: the schema, then the values
        $bad = $body;
        $bad['report']['kind'] = 'arf';
        self::assertSame(422, $post($bad)->status);
        $bad = $body;
        $bad['report']['passed'] = 11;
        $bad['report']['report_id'] = 'r-3';
        self::assertSame(422, $post($bad)->status, 'passed and failed must add up');
        $bad = $body;
        $bad['report']['rows'][0]['source_ip'] = 'not-an-ip';
        $bad['report']['report_id'] = 'r-4';
        self::assertSame(422, $post($bad)->status);
        $bad = $body;
        $bad['report']['org'] = "line\nbreak";
        $bad['report']['report_id'] = 'r-5';
        self::assertSame(422, $post($bad)->status);
        self::assertSame(415, $post('{}', ['content-type' => 'text/plain'])->status);
        self::assertSame(400, $post('{nope')->status);
        self::assertSame(413, $post(str_repeat(' ', 524289))->status);
        self::assertSame(401, $this->internal('POST', '/internal/v1/inbound-reports', $body, token: 'wrong-token-wrong-token-wrong-token-0000')->status);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mail_inbound_reports'));
    }

    /** @param array<string, string> $headers */
    private function outbound(string $message, array $headers = []): Response
    {
        return $this->internal('POST', '/internal/v1/outbound', $message, headers: $headers + [
            'Content-Type' => 'message/rfc822',
            'Mailkern-Account' => 'one@news-published.example',
            'Mailkern-Mail-From' => 'one@news-published.example',
            'Mailkern-Rcpt-To' => 'friend@example.net,gone@example.org',
            'Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1',
        ]);
    }

    /**
     * A message sent as or on behalf of another mailbox (M8.2d): with Mailkern-Sent-As equal to the envelope sender,
     * a live mailbox of the sender's own tenant (here a shared one) is sent from, recorded as the sender's; another
     * tenant's mailbox, a deleted one, the header without its envelope sender and the sender itself are refused as an
     * address the mailbox does not own.
     */
    public function testOutboundSentAsAnotherMailbox(): void
    {
        $tenant = $this->tenant('Sent as tenant');
        $this->readyToSend($tenant);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'news-published.example', Actor::system());
        $directory->addMailbox($tenant, 'one@news-published.example', self::MAILBOX_PASSWORD, Actor::system(), 5_000_000, null, ['imap', 'smtp']);
        $shared = $this->services->sharedMailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'team@news-published.example', 'members' => ['one@news-published.example']]);
        ['tenant' => $other] = $this->setUpMailbox('Sent as other tenant', 'other.example.net');
        $message = "From: team@news-published.example\r\nSender: one@news-published.example\r\nTo: friend@example.net\r\nSubject: mailkern sent as\r\n\r\nmailkern-body-text\r\n";
        $sent = fn (array $headers, string $trace): Response => $this->outbound($message, $headers + ['Mailkern-Rcpt-To' => 'friend@example.net', 'Mailkern-Trace-Id' => "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.$trace"]);

        $r = $sent(['Mailkern-Mail-From' => 'team@news-published.example', 'Mailkern-Sent-As' => 'team@news-published.example'], '1');
        self::assertSame(201, $r->status, $r->body);
        $this->assertMatches('internalOutbound', 201, $r->body);
        $row = $this->db->row('SELECT from_email, created_by_type FROM messages WHERE tenant_id = ?', [$tenant->id]);
        self::assertSame(['team@news-published.example', 'mailbox'], [(string) ($row['from_email'] ?? ''), (string) ($row['created_by_type'] ?? '')]);

        $cases = [
            'no header' => [['Mailkern-Mail-From' => 'team@news-published.example'], '2'],
            'another address than the envelope' => [['Mailkern-Mail-From' => 'team@news-published.example', 'Mailkern-Sent-As' => 'two@news-published.example'], '3'],
            'another tenant' => [['Mailkern-Mail-From' => 'inbox@other.example.net', 'Mailkern-Sent-As' => 'inbox@other.example.net'], '4'],
            'no such mailbox' => [['Mailkern-Mail-From' => 'nobody@news-published.example', 'Mailkern-Sent-As' => 'nobody@news-published.example'], '5'],
            'its own address' => [['Mailkern-Mail-From' => 'one@news-published.example', 'Mailkern-Sent-As' => 'one@news-published.example'], '6'],
        ];
        foreach ($cases as $name => [$headers, $trace]) {
            $no = $sent($headers, $trace);
            self::assertSame([403, 'sender_not_owned'], [$no->status, $no->data()['code'] ?? null], "$name: $no->body");
            $this->assertMatches('internalOutbound', 403, $no->body);
        }
        $this->services->sharedMailboxService()->delete($this->operatorActor(), $tenant->publicId, $shared->publicId);
        $gone = $sent(['Mailkern-Mail-From' => 'team@news-published.example', 'Mailkern-Sent-As' => 'team@news-published.example'], '7');
        self::assertSame([403, 'sender_not_owned'], [$gone->status, $gone->data()['code'] ?? null], $gone->body);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ?', [$tenant->id]));
        self::assertNotNull($other);
    }

    /**
     * #1553: a message that waited in mk-mail's outbound spool says when the mailbox submitted it. The ledger's queued
     * event and the audit record that time; a repeat of the trace id with the header stores nothing new; a header that
     * is not a time, older than 7 days or ahead is a 422; every refusal of today is unchanged. The mailbox answer
     * names the mailbox's own hourly send limit for the spool's local cap.
     */
    public function testOutboundSpooledAt(): void
    {
        $tenant = $this->tenant('Spooled tenant');
        $this->readyToSend($tenant);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'news-published.example', Actor::system());
        $mailbox = $directory->addMailbox($tenant, 'one@news-published.example', self::MAILBOX_PASSWORD, Actor::system(), 5_000_000, null, ['imap', 'smtp']);
        $message = "From: one@news-published.example\r\nTo: friend@example.net\r\nSubject: mailkern spooled\r\n\r\nmailkern-body-text\r\n";
        $now = new \DateTimeImmutable($this->db->now(), new \DateTimeZone('UTC'));
        $at = $now->modify('-3 hours');
        $headers = ['Mailkern-Rcpt-To' => 'friend@example.net', 'Mailkern-Spooled-At' => $at->setTimezone(new \DateTimeZone('+01:00'))->format(DATE_RFC3339)];

        $r = $this->outbound($message, $headers);
        self::assertSame(201, $r->status, $r->body);
        $this->assertMatches('internalOutbound', 201, $r->body);
        $want = $at->format('Y-m-d\TH:i:s\Z');
        $detail = json_decode((string) $this->db->value("SELECT e.detail FROM delivery_events e JOIN messages m ON m.id = e.message_id WHERE m.tenant_id = ? AND e.type = 'queued'", [$tenant->id]), true, 8, JSON_THROW_ON_ERROR);
        self::assertSame($want, $detail['spooled_at'] ?? null);
        $audit = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE tenant_id = ? AND action = 'messages.submitted'", [$tenant->id]), true, 8, JSON_THROW_ON_ERROR);
        self::assertSame([$want, 'mailbox'], [$audit['spooled_at'] ?? null, $audit['kind'] ?? null]);

        // handed over again after a crash: the same submission, nothing new
        $again = $this->outbound($message, $headers);
        self::assertSame([201, $r->data()['submission_id'], false], [$again->status, $again->data()['submission_id'], $again->data()['created']]);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ?', [$tenant->id]));

        foreach (['yesterday', '2026-13-01T00:00:00Z', $now->modify('-8 days')->format(DATE_RFC3339), $now->modify('+1 hour')->format(DATE_RFC3339)] as $i => $bad) {
            $no = $this->outbound($message, ['Mailkern-Spooled-At' => $bad, 'Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.' . (10 + $i)] + $headers);
            self::assertSame([422, 'invalid_spooled_at'], [$no->status, $no->data()['code'] ?? null], "$bad: $no->body");
            $this->assertMatches('internalOutbound', 422, $no->body);
        }
        // a paused mailbox is refused as before, spooled or not
        $this->db->execute("UPDATE mailboxes SET state = 'paused' WHERE id = ?", [$mailbox->id]);
        $paused = $this->outbound($message, ['Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.20'] + $headers);
        self::assertSame([403, 'sender_not_allowed'], [$paused->status, $paused->data()['code'] ?? null], $paused->body);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ?', [$tenant->id]));

        // the mailbox answer carries its own hourly send limit
        $this->db->execute("UPDATE mailboxes SET state = 'active', send_limit_hour = 40 WHERE id = ?", [$mailbox->id]);
        $answer = $this->internal('GET', '/internal/v1/recipients/one@news-published.example');
        self::assertSame(200, $answer->status, $answer->body);
        $this->assertMatches('internalRecipient', 200, $answer->body);
        self::assertSame(40, $answer->data()['send_limit_hour'] ?? null);
    }

    /**
     * A message a mailbox submitted for other domains (M2.3) goes into the sending path as the mailbox: its domain
     * must be a verified sending domain of the tenant, suppressions apply, and a repeat of the same trace id stores
     * nothing new.
     */
    public function testOutbound(): void
    {
        $log = fopen('php://memory', 'w+b');
        $this->services->useLogger(new Logger('debug', $log));
        $tenant = $this->tenant('Outbound tenant');
        $this->readyToSend($tenant);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'news-published.example', Actor::system());
        $mailbox = $directory->addMailbox($tenant, 'one@news-published.example', self::MAILBOX_PASSWORD, Actor::system(), 5_000_000, null, ['imap', 'smtp']);
        $this->services->suppressionService()->create($this->operatorActor(), $tenant->publicId, ['email' => 'gone@example.org']);
        $message = "DKIM-Signature: v=1; a=ed25519-sha256; d=news-published.example; s=mailkern-202612e; b=x\r\n"
            . "From: one@news-published.example\r\nTo: friend@example.net\r\nSubject: mailkern outbound\r\n\r\nmailkern-body-text\r\n";

        $r = $this->outbound($message);
        self::assertSame(201, $r->status, $r->body);
        $this->assertMatches('internalOutbound', 201, $r->body);
        self::assertTrue($r->data()['created']);
        self::assertSame([['to' => 'friend@example.net', 'state' => 'queued'], ['to' => 'gone@example.org', 'state' => 'suppressed']], $r->data()['recipients']);
        $submission = $r->data()['submission_id'];
        self::assertSame(2, (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ?', [$tenant->id]));
        // sent as the mailbox, and the example answer the Go client decodes has the same keys
        self::assertSame(['mailbox'], array_values(array_unique(array_map('strval', $this->db->column('SELECT created_by_type FROM messages WHERE tenant_id = ?', [$tenant->id])))));
        $example = json_decode((string) file_get_contents(dirname(__DIR__, 2) . '/mailserver/internal/controlplane/testdata/outbound.json'), true, 16, JSON_THROW_ON_ERROR);
        self::assertSame(array_keys($example), array_keys($r->data()));

        // the same trace id again: the same submission, nothing new
        $again = $this->outbound($message);
        self::assertSame([201, $submission, false], [$again->status, $again->data()['submission_id'], $again->data()['created']]);
        self::assertSame(2, (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ?', [$tenant->id]));

        // refusals
        $cases = [
            'another sender' => [['Mailkern-Mail-From' => 'two@news-published.example'], 403, 'sender_not_owned'],
            'no such mailbox' => [['Mailkern-Account' => 'nobody@news-published.example'], 403, 'sender_not_allowed'],
            'a bad trace' => [['Mailkern-Trace-Id' => 'tr_short.1'], 400, 'bad_envelope'],
            'no recipients' => [['Mailkern-Rcpt-To' => ''], 400, 'bad_envelope'],
            'not a message' => [['Content-Type' => 'application/json'], 415, 'unsupported_media_type'],
            'too many recipients' => [['Mailkern-Rcpt-To' => implode(',', array_map(static fn (int $i): string => "r$i@example.net", range(1, 51))), 'Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2'], 422, 'validation_failed'],
        ];
        foreach ($cases as $name => [$headers, $status, $code]) {
            $no = $this->outbound($message, $headers);
            self::assertSame([$status, $code], [$no->status, $no->data()['code'] ?? null], "$name: $no->body");
            $this->assertMatches('internalOutbound', $status, $no->body);
        }
        $large = $this->outbound(str_repeat('x', MessageRules::MAX_BYTES + 1), ['Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.3']);
        self::assertSame([413, 'too_large'], [$large->status, $large->data()['code']]);
        $unsigned = $this->internal('POST', '/internal/v1/outbound', $message, null, headers: ['Content-Type' => 'message/rfc822']);
        self::assertSame(401, $unsigned->status);

        // a header From on another domain than the envelope's
        $forged = $this->outbound(str_replace('From: one@news-published.example', 'From: boss@other.example', $message), ['Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.4']);
        self::assertSame([422, 'validation_failed'], [$forged->status, $forged->data()['code']], $forged->body);

        // a mailbox paused, without SMTP, or of a suspended tenant
        foreach ([
            ["UPDATE mailboxes SET state = 'paused' WHERE id = ?", $mailbox->id, "UPDATE mailboxes SET state = 'active' WHERE id = ?"],
            ["UPDATE mailboxes SET protocols = 'imap' WHERE id = ?", $mailbox->id, "UPDATE mailboxes SET protocols = 'imap,smtp' WHERE id = ?"],
        ] as [$off, $id, $on]) {
            $this->db->execute($off, [$id]);
            $no = $this->outbound($message, ['Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.5']);
            self::assertSame([403, 'sender_not_allowed'], [$no->status, $no->data()['code']], $off);
            $this->db->execute($on, [$id]);
        }
        self::assertSame(201, $this->outbound($message, ['Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.6'])->status);

        // a mail domain that is not a verified sending domain of the tenant
        $this->setUpMailbox('Outbound tenant 2', 'mail.example.com', 'one');
        $unverified = $this->outbound(str_replace('news-published.example', 'mail.example.com', $message), [
            'Mailkern-Account' => 'one@mail.example.com', 'Mailkern-Mail-From' => 'one@mail.example.com', 'Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.7',
        ]);
        self::assertSame([422, 'validation_failed'], [$unverified->status, $unverified->data()['code']], $unverified->body);
        self::assertStringContainsString("mail.example.com is not one of this tenant's sending domains", $unverified->body);

        rewind($log);
        $logged = (string) stream_get_contents($log);
        self::assertStringNotContainsString('mailkern-body-text', $logged);
        self::assertStringNotContainsString('friend@example.net', $logged);

        // erasing the mailbox detaches it from the messages it sent; they keep its address as a label
        $mailboxes = $this->services->mailboxService();
        $operator = $this->operatorActor();
        $mailboxes->delete($operator, $tenant->publicId, $mailbox->publicId);
        $preview = $mailboxes->previewHardDelete($operator, $tenant->publicId, $mailbox->publicId);
        self::assertContains('record', array_column($preview['will_detach'], 'type'));
        $mailboxes->hardDelete($operator, $tenant->publicId, $mailbox->publicId, (string) $preview['confirm_token']);
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM messages WHERE created_by_type = 'mailbox' AND created_by_id IS NOT NULL"));
        self::assertSame(['one@news-published.example'], array_values(array_unique(array_map('strval', $this->db->column('SELECT created_by_label FROM messages WHERE tenant_id = ?', [$tenant->id])))));
    }

    /**
     * #1547: a bounce for mail that waited past its deadline in mk-mail's spool. With Mailkern-Bounce and an empty
     * Mail-From it goes out through the full mailbox's tenant from MAILER-DAEMON at its domain, recorded as the
     * system's, even while the mailbox is paused, and without counting in the mailbox's limits; without the flag an
     * empty Mail-From stays 400, and a suppressed sender stays suppressed. A hard bounce of it makes no mailbox report.
     */
    public function testOutboundBounce(): void
    {
        $tenant = $this->tenant('Bounce tenant');
        $this->readyToSend($tenant);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'news-published.example', Actor::system());
        $mailbox = $directory->addMailbox($tenant, 'one@news-published.example', self::MAILBOX_PASSWORD, Actor::system(), 5_000_000, null, ['imap']);
        $this->services->suppressionService()->create($this->operatorActor(), $tenant->publicId, ['email' => 'gone@example.org']);
        $dsn = "From: Mail Delivery System <MAILER-DAEMON@news-published.example>\r\nTo: <friend@example.net>\r\nSubject: Undelivered mail\r\n"
            . "Auto-Submitted: auto-replied\r\n\r\nmailkern-bounce-text\r\n";
        $bounce = fn (array $headers, string $trace): Response => $this->outbound($dsn, $headers + [
            'Mailkern-Bounce' => '1', 'Mailkern-Mail-From' => '', 'Mailkern-Rcpt-To' => 'friend@example.net', 'Mailkern-Trace-Id' => "tr_BBCDEFGHIJKLMNOPQRSTUVWXYZ.$trace",
        ]);

        // without the flag, an empty envelope sender is refused as before
        $plain = $this->outbound($dsn, ['Mailkern-Mail-From' => '', 'Mailkern-Trace-Id' => 'tr_BBCDEFGHIJKLMNOPQRSTUVWXYZ.9']);
        self::assertSame([400, 'bad_envelope'], [$plain->status, $plain->data()['code'] ?? null], $plain->body);
        // with the flag, a Mail-From is refused, and so is a bad flag
        $withFrom = $bounce(['Mailkern-Mail-From' => 'one@news-published.example'], '8');
        self::assertSame(400, $withFrom->status, $withFrom->body);
        self::assertSame(400, $bounce(['Mailkern-Bounce' => 'yes'], '8')->status);

        // the mailbox is paused and may not use SMTP: its bounce is still sent, as the system's, from MAILER-DAEMON
        $this->db->execute("UPDATE mailboxes SET state = 'paused' WHERE id = ?", [$mailbox->id]);
        $hourBefore = (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ? AND created_by_type = ?', [$tenant->id, 'mailbox']);
        $r = $bounce([], '1');
        self::assertSame(201, $r->status, $r->body);
        $this->assertMatches('internalOutbound', 201, $r->body);
        $row = $this->db->row('SELECT id, from_email, created_by_type FROM messages WHERE tenant_id = ?', [$tenant->id]);
        self::assertSame(['mailer-daemon@news-published.example', 'system'], [(string) ($row['from_email'] ?? ''), (string) ($row['created_by_type'] ?? '')]);
        self::assertSame($hourBefore, (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ? AND created_by_type = ?', [$tenant->id, 'mailbox']));
        self::assertSame(0, (int) $this->db->value('SELECT COALESCE(SUM(recipients), 0) FROM mailbox_send_hours WHERE mailbox_id = ?', [$mailbox->id]), 'the mailbox\'s limits are not counted');

        // a repeat of the same trace id is the same submission
        $again = $bounce([], '1');
        self::assertSame([201, $r->data()['submission_id'], false], [$again->status, $again->data()['submission_id'], $again->data()['created']]);

        // a suppressed sender is suppressed
        $sup = $bounce(['Mailkern-Rcpt-To' => 'gone@example.org'], '2');
        self::assertSame([201, [['to' => 'gone@example.org', 'state' => 'suppressed']]], [$sup->status, $sup->data()['recipients']], $sup->body);

        // a hard bounce of the bounce makes no mailbox report: the row is not the mailbox's
        $this->services->mailboxReports()->handle([
            'event_type' => 'message.hard_bounced', 'tenant_id' => $tenant->id, 'message_id' => (int) $row['id'], 'created_at' => '2026-12-20 12:00:00',
            'payload' => ['occurred_at' => '2026-12-20T12:00:00Z', 'detail' => ['status' => '5.1.1', 'diagnostic' => 'smtp; 550 5.1.1 unknown']],
        ]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_reports'));

        // a deleted tenant: refused, suspended before or not (#1779)
        $this->suspend($tenant);
        $this->services->tenantService()->delete($this->operatorActor(), $tenant->publicId);
        $gone = $bounce([], '3');
        self::assertSame([403, 'sender_not_allowed'], [$gone->status, $gone->data()['code'] ?? null], $gone->body);
        $this->assertMatches('internalOutbound', 403, $gone->body);
    }

    private function suspend(Tenant $tenant): void
    {
        $version = $this->services->tenantRepository()->find($tenant->publicId)?->version;
        $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $version, ['status' => 'suspended']);
    }

    /** A tenant ready to send from $domain, with the mailbox held@ on it. */
    private function withHeldMailbox(Tenant $tenant, string $domain): void
    {
        $this->readyToSend($tenant, $domain);
        $this->services->mailDirectory()->addDomain($tenant, $domain, Actor::system());
        $this->services->mailDirectory()->addMailbox($tenant, "held@$domain", self::MAILBOX_PASSWORD, Actor::system(), 5_000_000, null, ['imap', 'smtp']);
    }

    /** Hands over the expiry notice mk-mail writes after 31 days (its own test holds the file to that) for held@$domain. */
    private function expiryNotice(string $domain, int $n = 1, string $to = 'sender@example.org'): Response
    {
        $notice = (string) file_get_contents(dirname(__DIR__, 2) . '/mailserver/internal/controlplane/testdata/expiry-notice.eml');
        $notice = str_replace(["\n", 'news-published.example'], ["\r\n", $domain], $notice);
        return $this->outbound($notice, [
            'Mailkern-Account' => "held@$domain", 'Mailkern-Bounce' => '1', 'Mailkern-Mail-From' => '', 'Mailkern-Rcpt-To' => $to,
            'Mailkern-Trace-Id' => "tr_CBCDEFGHIJKLMNOPQRSTUVWXYZ.$n",
        ]);
    }

    /** The row of the notice handed over with this trace number. @return array<string, mixed> */
    private function noticeRow(int $n = 1): array
    {
        $row = $this->db->row('SELECT m.* FROM messages m JOIN message_bodies b ON b.id = m.body_id WHERE b.idempotency_key = ?', ["mk-mail:tr_CBCDEFGHIJKLMNOPQRSTUVWXYZ.$n"]);
        self::assertNotNull($row);
        return $row;
    }

    /**
     * #1779, the second half of the way (the first is mk-mail's TestAnOutsideSenderOfASuspendedTenantGetsOneNotice):
     * the notice about mail that waited 31 days for a suspended tenant is taken, and SES gets it once, for the outside
     * sender, without the word "suspended". Everything else of that tenant stays stopped.
     */
    public function testASuspendedTenantSendsItsExpiryNoticeAndNothingElse(): void
    {
        $domain = 'news-published.example';
        $tenant = $this->tenant('Suspended tenant');
        $this->withHeldMailbox($tenant, $domain);
        $smtpKey = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp')['id'];
        $operator = $this->operatorActor();
        // queued before the suspension: by API, scheduled, and one that only looks like a notice
        $before = [
            'api' => $this->sendAs($operator, $tenant),
            'scheduled' => $this->sendAs($operator, $tenant, ['scheduled_at' => $this->clock->now()->modify('+1 hour')->format(DATE_RFC3339)]),
            'mailer-daemon' => $this->sendAs($operator, $tenant, ['from' => "mailer-daemon@$domain", 'subject' => 'Undelivered mail: hello']),
        ];
        $this->suspend($tenant);

        // new mail is refused: by API, by SMTP with a key, and from the mailbox
        try {
            $this->sendAs($operator, $tenant);
            self::fail('A suspended tenant sent by API.');
        } catch (Failure $e) {
            self::assertSame([409, 'sending_blocked'], [$e->status, $e->errorCode]);
        }
        $plain = "From: held@$domain\r\nTo: friend@example.net\r\nSubject: x\r\n\r\nx\r\n";
        $byKey = $this->outbound($plain, ['Mailkern-Account' => '', 'Mailkern-Api-Key' => $smtpKey, 'Mailkern-Mail-From' => "held@$domain", 'Mailkern-Trace-Id' => 'tr_DBCDEFGHIJKLMNOPQRSTUVWXYZ.1']);
        self::assertSame([409, 'sending_blocked'], [$byKey->status, $byKey->data()['code'] ?? null], $byKey->body);
        $byMailbox = $this->outbound($plain, ['Mailkern-Account' => "held@$domain", 'Mailkern-Mail-From' => "held@$domain", 'Mailkern-Trace-Id' => 'tr_DBCDEFGHIJKLMNOPQRSTUVWXYZ.2']);
        self::assertSame([403, 'sender_not_allowed'], [$byMailbox->status, $byMailbox->data()['code'] ?? null], $byMailbox->body);

        // the notice is taken, and handed over again it is the same one
        $r = $this->expiryNotice($domain);
        self::assertSame(201, $r->status, $r->body);
        $this->assertMatches('internalOutbound', 201, $r->body);
        self::assertSame([['to' => 'sender@example.org', 'state' => 'queued']], $r->data()['recipients']);
        $again = $this->expiryNotice($domain);
        self::assertSame([201, $r->data()['submission_id'], false], [$again->status, $again->data()['submission_id'], $again->data()['created']]);

        // SES gets the notice, once, and nothing of what waited, also when the scheduled time has come
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(1));
        $this->clock->advance('PT2H');
        $this->runDelivery();
        $this->clock->advance('PT16M');
        $this->runDelivery();
        self::assertCount(1, $this->aws->calls);
        $sent = $this->aws->calls[0]['args'];
        self::assertSame(['sender@example.org'], $sent['Destination']['ToAddresses']);
        $raw = str_replace("=\r\n", '', (string) $sent['Content']['Raw']['Data']);
        self::assertStringContainsString('the mailbox is not accepting mail. It waited 30 days', $raw);
        self::assertStringNotContainsStringIgnoringCase('suspend', $raw);
        self::assertSame('accepted', $this->noticeRow()['state']);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE expiry_notice = 1'));
        foreach ($before as $what => $submission) {
            $row = $this->messageRow($submission['messages'][0]->publicId);
            self::assertSame(['queued', 'Held: the tenant may not send (tenant_suspended).'], [$row['state'], $row['last_error']], $what);
        }
    }

    /** #1779: the same for a tenant under a suspended parent, until the parent is deleted. */
    public function testATenantUnderASuspendedParentSendsItsExpiryNotice(): void
    {
        $parent = $this->tenant('Parent tenant');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $parent->publicId, ['name' => 'Child tenant']);
        $this->withHeldMailbox($child, 'child-published.example');
        $this->suspend($parent);

        $r = $this->expiryNotice('child-published.example');
        self::assertSame(201, $r->status, $r->body);
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(1));
        $this->runDelivery();
        self::assertSame('accepted', $this->noticeRow()['state']);

        // taken while the parent was suspended, but the parent is deleted before it goes out: held
        self::assertSame(201, $this->expiryNotice('child-published.example', 2)->status);
        $this->services->tenantService()->delete($this->operatorActor(), $parent->publicId);
        $this->runDelivery();
        self::assertSame(['queued', 'Held: the tenant may not send (tenant_deleted).'], [$this->noticeRow(2)['state'], $this->noticeRow(2)['last_error']]);
        self::assertSame(403, $this->expiryNotice('child-published.example', 3)->status);
        self::assertCount(1, $this->aws->calls);
    }

    /** #1779: a suppressed receiver, the daily limit and an unverified domain stop a suspended tenant's notice as before. */
    public function testWhatElseStopsAnExpiryNoticeStillDoes(): void
    {
        $domain = 'news-published.example';
        $tenant = $this->tenant('Suspended tenant');
        $this->withHeldMailbox($tenant, $domain);
        $operator = $this->operatorActor();
        $this->services->suppressionService()->create($operator, $tenant->publicId, ['email' => 'gone@example.org']);
        $version = $this->services->tenantRepository()->find($tenant->publicId)?->version;
        $this->services->tenantService()->update($operator, $tenant->publicId, $version, ['limits' => ['daily_messages' => 1]]);
        $this->suspend($tenant);

        $suppressed = $this->expiryNotice($domain, 1, 'gone@example.org');
        self::assertSame([['to' => 'gone@example.org', 'state' => 'suppressed']], $suppressed->data()['recipients'] ?? null, $suppressed->body);

        $this->services->usageRecorder()->increment($tenant->id, UsageRecorder::ACCEPTED, 1);
        self::assertSame(201, $this->expiryNotice($domain, 2)->status);
        $this->runDelivery();
        self::assertSame('queued', $this->noticeRow(2)['state']);
        self::assertStringStartsWith(SendingPolicy::DAILY_LIMIT_HELD, (string) $this->noticeRow(2)['last_error']);

        $this->db->execute("UPDATE sending_domains SET state = 'failing' WHERE tenant_id = ?", [$tenant->id]);
        $unverified = $this->expiryNotice($domain, 3);
        self::assertSame([422, 'validation_failed'], [$unverified->status, $unverified->data()['code'] ?? null], $unverified->body);
        self::assertSame([], $this->aws->calls);
    }

    /**
     * M5.2b: a mailbox sends as one of its aliases. The mailbox answer names its live aliases; the outbound call takes
     * one as the envelope sender, sends from it as the mailbox and counts it in the mailbox's limits; an alias in a
     * deleted domain, or another mailbox's alias, stays sender_not_owned.
     */
    public function testOutboundAsAnAlias(): void
    {
        $tenant = $this->tenant('Alias outbound tenant');
        $this->readyToSend($tenant);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'news-published.example', Actor::system());
        $directory->addDomain($tenant, 'gone-mail.example', Actor::system());
        $mailbox = $directory->addMailbox($tenant, 'one@news-published.example', self::MAILBOX_PASSWORD, Actor::system(), 5_000_000, null, ['imap', 'smtp']);
        $other = $directory->addMailbox($tenant, 'two@news-published.example', self::MAILBOX_PASSWORD, Actor::system(), 5_000_000, null, ['imap', 'smtp']);
        $alias = fn (int $mailboxId, string $address): int => $this->db->insert('mail_aliases', [
            'tenant_id' => $tenant->id, 'mailbox_id' => $mailboxId, 'address' => $address, 'created_at' => $this->db->now(),
            'mail_domain_id' => (int) $this->db->value('SELECT id FROM mail_domains WHERE domain = ?', [substr($address, strpos($address, '@') + 1)]),
        ]);
        $alias($mailbox->id, 'sales@news-published.example');
        $alias($mailbox->id, 'hello@gone-mail.example');
        $alias($other->id, 'help@news-published.example');
        $this->db->execute("UPDATE mail_domains SET deleted_at = NOW(3) WHERE domain = 'gone-mail.example'");

        // the answers name the live aliases only, sorted; an alias answered as a recipient names them too
        foreach (['/internal/v1/recipients/one@news-published.example', '/internal/v1/recipients/sales@news-published.example'] as $path) {
            $r = $this->internal('GET', $path);
            self::assertSame(200, $r->status, $r->body);
            $this->assertMatches('internalRecipient', 200, $r->body);
            self::assertSame(['sales@news-published.example'], $r->data()['aliases'], $path);
        }
        $login = $this->internal('POST', '/internal/v1/auth', ['username' => 'one@news-published.example', 'password' => self::MAILBOX_PASSWORD, 'protocol' => 'smtp']);
        self::assertSame(['sales@news-published.example'], $login->data()['aliases']);
        $this->assertMatches('internalAuth', 200, $login->body);
        self::assertSame(['help@news-published.example'], $this->internal('GET', '/internal/v1/recipients/two@news-published.example')->data()['aliases']);

        $message = "From: Sales <sales@news-published.example>\r\nTo: friend@example.net\r\nSubject: mailkern alias outbound\r\n\r\nmailkern-body-text\r\n";
        $r = $this->outbound($message, ['Mailkern-Mail-From' => 'Sales@News-Published.example', 'Mailkern-Rcpt-To' => 'friend@example.net']);
        self::assertSame(201, $r->status, $r->body);
        $this->assertMatches('internalOutbound', 201, $r->body);
        $sent = $this->db->row('SELECT from_email, created_by_type, created_by_id FROM messages WHERE tenant_id = ?', [$tenant->id]);
        self::assertSame(['sales@news-published.example', 'mailbox', $mailbox->id], [(string) $sent['from_email'], (string) $sent['created_by_type'], (int) $sent['created_by_id']]);
        self::assertSame(1, (int) $this->db->value('SELECT COALESCE(SUM(recipients), 0) FROM mailbox_send_hours WHERE mailbox_id = ?', [$mailbox->id]));

        foreach ([
            'an alias in a deleted domain' => 'hello@gone-mail.example',
            "another mailbox's alias" => 'help@news-published.example',
            'not an address of the tenant' => 'sales@example.org',
        ] as $name => $from) {
            $no = $this->outbound(str_replace('sales@news-published.example', $from, $message), ['Mailkern-Mail-From' => $from, 'Mailkern-Rcpt-To' => 'friend@example.net', 'Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2']);
            self::assertSame([403, 'sender_not_owned'], [$no->status, $no->data()['code'] ?? null], "$name: $no->body");
            $this->assertMatches('internalOutbound', 403, $no->body);
        }

        // the header From must still be on the envelope sender's domain
        $forged = $this->outbound(str_replace('From: Sales <sales@news-published.example>', 'From: boss@other.example', $message), ['Mailkern-Mail-From' => 'sales@news-published.example', 'Mailkern-Rcpt-To' => 'friend@example.net', 'Mailkern-Trace-Id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.3']);
        self::assertSame([422, 'validation_failed'], [$forged->status, $forged->data()['code']], $forged->body);
    }

    public function testDkimKeys(): void
    {
        $log = fopen('php://memory', 'w+b');
        $this->services->useLogger(new Logger('debug', $log));
        $dns = new FakeDnsResolver();
        $this->services->useDnsResolver($dns);
        $tenant = $this->tenant('Dkim tenant');
        $service = $this->services->mailDomainService();
        $domain = $service->create(Actor::system(), $tenant->publicId, ['domain' => 'mail.example.com']);

        // keys made but no record found yet: a domain that is not signed
        $none = $this->internal('GET', '/internal/v1/dkim-keys/MAIL.example.com');
        self::assertSame(200, $none->status, $none->body);
        $this->assertMatches('internalDkimKeys', 200, $none->body);
        self::assertSame(['domain' => 'mail.example.com', 'keys' => []], $none->data());
        self::assertSame('no-store', $none->headers['Cache-Control'] ?? null);

        foreach ($service->dkimRecords($domain) as $record) {
            $dns->publish((string) $record['name'], 'TXT', [(string) $record['value']]);
        }
        $service->check(Actor::system(), $tenant->publicId, $domain->publicId);
        $r = $this->internal('GET', '/internal/v1/dkim-keys/mail.example.com');
        self::assertSame(200, $r->status, $r->body);
        $this->assertMatches('internalDkimKeys', 200, $r->body);
        self::assertSame([['mailkern-202612e', 'ed25519-sha256'], ['mailkern-202612r', 'rsa-sha256']], array_map(static fn (array $k): array => [$k['selector'], $k['algorithm']], $r->data()['keys']));
        // the example the Go client is tested with has the same keys as the real answer
        $example = json_decode((string) file_get_contents(dirname(__DIR__, 2) . '/mailserver/internal/controlplane/testdata/dkim-keys.json'), true, 16, JSON_THROW_ON_ERROR);
        self::assertSame(array_keys($example), array_keys($r->data()));
        self::assertSame(array_keys($example['keys'][0]), array_keys($r->data()['keys'][0]));

        foreach (['other.example.com', 'not a domain', str_repeat('a', 300) . '.example'] as $other) {
            $miss = $this->internal('GET', '/internal/v1/dkim-keys/' . rawurlencode($other));
            self::assertSame([404, 'not_local'], [$miss->status, $miss->data()['code']], $other);
            $this->assertMatches('internalDkimKeys', 404, $miss->body);
        }
        self::assertSame(401, $this->internal('GET', '/internal/v1/dkim-keys/mail.example.com', token: 'mailkern-wrong-token-0123456789abcdef0123')->status);
        self::assertSame(404, $this->internal('GET', '/internal/v1/dkim-keys/mail.example.com', port: null)->status);

        // no private key in the log
        rewind($log);
        $logged = (string) stream_get_contents($log);
        foreach ($r->data()['keys'] as $key) {
            self::assertStringNotContainsString(substr((string) $key['private_key'], 20, 40), $logged);
        }

        // a deleted domain has no keys to sign with
        $service->delete(Actor::system(), $tenant->publicId, $domain->publicId);
        self::assertSame(404, $this->internal('GET', '/internal/v1/dkim-keys/mail.example.com')->status);
    }

    public function testDirectoryRules(): void
    {
        $tenant = $this->tenant('Rules');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'Rules.Example.com', Actor::system());
        $storeId = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]);
        self::assertMatchesRegularExpression('/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/', $storeId);
        // a second domain keeps the tenant's store id
        $directory->addDomain($tenant, 'two.example.com', Actor::system());
        self::assertSame($storeId, (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]));

        $this->assertRefused(fn () => $directory->addDomain($tenant, 'rules.example.com', Actor::system()), 409, 'domain_taken');
        foreach (['localhost', '-a.example.com', 'a..example.com', 'exa mple.com', ''] as $bad) {
            $this->assertRefused(fn () => $directory->addDomain($tenant, $bad, Actor::system()), 422, 'validation_failed');
        }
        foreach (['"a b"@rules.example.com', '.a@rules.example.com', 'a..b@rules.example.com', str_repeat('a', 65) . '@rules.example.com', 'a@other.example.com'] as $bad) {
            $this->assertRefused(fn () => $directory->addMailbox($tenant, $bad, self::MAILBOX_PASSWORD, Actor::system()), 422, 'validation_failed');
        }
        $this->assertRefused(fn () => $directory->addMailbox($tenant, 'a@rules.example.com', 'short', Actor::system()), 422, 'validation_failed');
        $this->assertRefused(fn () => $directory->addMailbox($tenant, 'a@rules.example.com', self::MAILBOX_PASSWORD, Actor::system(), -1), 422, 'validation_failed');
        $this->assertRefused(fn () => $directory->addMailbox($tenant, 'a@rules.example.com', self::MAILBOX_PASSWORD, Actor::system(), null, MailDirectory::MAX_QUOTA_MESSAGES + 1), 422, 'validation_failed');
        $this->assertRefused(fn () => $directory->addMailbox($tenant, 'a@rules.example.com', self::MAILBOX_PASSWORD, Actor::system(), protocols: ['imap', 'Not a name']), 422, 'validation_failed');
        $a = $directory->addMailbox($tenant, 'A@rules.example.com', self::MAILBOX_PASSWORD, Actor::system());
        self::assertSame('a@rules.example.com', $a->address);
        // #778, #1491: an extension's protocol is off by default everywhere: a new mailbox gets the core's, and logs in
        // with an extension's only once it is listed.
        self::assertSame(Mailbox::DEFAULT_PROTOCOLS, $a->protocols);
        self::assertSame(['imap', 'pop3', 'smtp', 'jmap', 'caldav'], $a->protocols);
        $this->assertRefused(fn () => $directory->authenticate('a@rules.example.com', self::MAILBOX_PASSWORD, 'devsync'), 403, 'protocol_not_allowed');
        $ext = $directory->addMailbox($tenant, 'ext@rules.example.com', self::MAILBOX_PASSWORD, Actor::system(), protocols: ['imap', 'devsync']);
        self::assertSame(['imap', 'devsync'], $ext->protocols);
        self::assertSame('ext@rules.example.com', $directory->authenticate('ext@rules.example.com', self::MAILBOX_PASSWORD, 'devsync')->address);
        self::assertSame('imap,devsync', $this->db->value('SELECT protocols FROM mailboxes WHERE address = ?', ['ext@rules.example.com']));
        $this->assertRefused(fn () => $directory->addMailbox($tenant, 'a@rules.example.com', self::MAILBOX_PASSWORD, Actor::system()), 409, 'address_taken');
        self::assertNotSame($a->storeId, $directory->addMailbox($tenant, 'b@rules.example.com', self::MAILBOX_PASSWORD, Actor::system())->storeId);
    }
}
