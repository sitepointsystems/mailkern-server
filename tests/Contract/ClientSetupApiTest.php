<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\ConfigException;
use Mailkern\Kernel\Services;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeExtensionSource;
use Mailkern\Tests\Support\FakeMailboxData;
use Mailkern\Tests\Support\SampleExtension;

/**
 * Mail client set-up through the real kernel (work item #515): autoconfig at every URL a client asks, Autodiscover
 * for Outlook, only for a domain the mail server serves, with the same servers the domain's SRV records name, and no
 * secret in any answer. No session and no key: a client asks before it has an account.
 */
final class ClientSetupApiTest extends AppTestCase
{
    private const string MAILBOX_PASSWORD = 'mailkern-mailbox-password';
    private const array SETTINGS = ['MAILSERVER_CLIENT_HOST' => 'mail.mailkern.example', 'MAILSERVER_CLIENT_IMAPS_PORT' => '', 'MAILSERVER_CLIENT_SUBMISSIONS_PORT' => ''];

    protected function setUp(): void
    {
        parent::setUp();
        $this->useSettings(self::SETTINGS);
        $tenant = $this->tenant('Mail tenant');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'example.com', Actor::system());
        $directory->addMailbox($tenant, 'fred@example.com', self::MAILBOX_PASSWORD, Actor::system(), 5_000_000, null, ['imap', 'smtp']);
    }

    /** @param array<string, string> $settings */
    private function useSettings(array $settings): void
    {
        $this->services = new Services($this->configWith($settings), $this->clock);
    }

    /**
     * @param array<string, string> $query
     * @param array<string, string> $headers
     */
    private function send(string $method, string $path, array $query = [], array $headers = [], string $body = ''): Response
    {
        return $this->services->httpKernel()->handle(new Request($method, $path, 'cs-' . bin2hex(random_bytes(4)), $headers, $query, $body, [], [], '198.51.100.7'));
    }

    private static function autodiscoverBody(string $address): string
    {
        return '<?xml version="1.0" encoding="utf-8"?><Autodiscover xmlns="http://schemas.microsoft.com/exchange/autodiscover/outlook/requestschema/2006"><Request>'
            . "<EMailAddress>$address</EMailAddress>"
            . '<AcceptableResponseSchema>http://schemas.microsoft.com/exchange/autodiscover/outlook/responseschema/2006a</AcceptableResponseSchema></Request></Autodiscover>';
    }

    public function testAutoconfigAnswersAtEveryUrlAClientAsks(): void
    {
        $golden = (string) file_get_contents(dirname(__DIR__) . '/Unit/Fixtures/client-setup/autoconfig-example.com.xml');
        $asks = [
            'draft URL on autoconfig.<domain>' => ['/.well-known/client-autoconfig.xml', ['emailaddress' => 'fred@example.com'], ['host' => 'autoconfig.example.com']],
            'autoconfig.<domain>' => ['/mail/config-v1.1.xml', ['emailaddress' => 'fred@example.com'], ['host' => 'autoconfig.example.com']],
            'autoconfig.<domain> without the address' => ['/mail/config-v1.1.xml', [], ['host' => 'autoconfig.example.com']],
            'well-known on the domain' => ['/.well-known/autoconfig/mail/config-v1.1.xml', [], ['host' => 'example.com']],
            'the MX route: autoconfig.<MX domain> with the address' => ['/mail/config-v1.1.xml', ['emailaddress' => 'fred@example.com'], ['host' => 'autoconfig.mailkern.example']],
            'the ISP database form (the local demo)' => ['/autoconfig/v1.1/example.com', [], ['host' => '127.0.0.1:8080']],
        ];
        foreach ($asks as $what => [$path, $query, $headers]) {
            $response = $this->send('GET', $path, $query, $headers);
            self::assertSame(200, $response->status, $what);
            self::assertSame('application/xml; charset=utf-8', $response->headers['Content-Type'] ?? null, $what);
            self::assertSame($golden, $response->body, $what);
        }
        self::assertSame(200, $this->send('HEAD', '/mail/config-v1.1.xml', [], ['host' => 'autoconfig.example.com'])->status);
    }

    public function testOnlyAServedDomainGetsAnAnswer(): void
    {
        $unknown = [
            ['/mail/config-v1.1.xml', ['emailaddress' => 'fred@example.org'], ['host' => 'autoconfig.example.org']],
            ['/mail/config-v1.1.xml', [], ['host' => 'autoconfig.mailkern.example']],
            ['/autoconfig/v1.1/example.org', [], []],
            ['/autoconfig/v1.1/not a domain', [], []],
            ['/.well-known/client-autoconfig.xml', ['emailaddress' => 'not an address'], ['host' => 'autoconfig.example.com']],
        ];
        foreach ($unknown as [$path, $query, $headers]) {
            self::assertSame(404, $this->send('GET', $path, $query, $headers)->status, $path . ' ' . json_encode($query));
        }
        self::assertSame(404, $this->send('POST', '/autodiscover/autodiscover.xml', [], [], self::autodiscoverBody('fred@example.org'))->status);

        $this->db->execute('UPDATE mail_domains SET inbound_enabled = 0 WHERE domain = ?', ['example.com']);
        self::assertSame(404, $this->send('GET', '/autoconfig/v1.1/example.com')->status, 'inbound off: not served');
    }

    public function testTheAnswerDoesNotTellWhichMailboxesExist(): void
    {
        $known = $this->send('GET', '/mail/config-v1.1.xml', ['emailaddress' => 'fred@example.com'], ['host' => 'autoconfig.example.com']);
        $unknown = $this->send('GET', '/mail/config-v1.1.xml', ['emailaddress' => 'nobody-here@example.com'], ['host' => 'autoconfig.example.com']);
        self::assertSame([$known->status, $known->body], [$unknown->status, $unknown->body]);
    }

    public function testAutodiscoverAnswersOutlookWithImapAndSmtp(): void
    {
        $golden = (string) file_get_contents(dirname(__DIR__) . '/Unit/Fixtures/client-setup/autodiscover-fred@example.com.xml');
        foreach (['/autodiscover/autodiscover.xml', '/Autodiscover/Autodiscover.xml'] as $path) {
            $response = $this->send('POST', $path, [], ['host' => 'autodiscover.example.com', 'content-type' => 'text/xml'], self::autodiscoverBody('Fred@Example.com'));
            self::assertSame(200, $response->status, $path);
            self::assertSame($golden, $response->body, $path);
            self::assertSame('no-store', $response->headers['Cache-Control'] ?? null);
        }
        $bad = $this->send('POST', '/autodiscover/autodiscover.xml', [], [], 'not xml');
        self::assertSame(400, $bad->status);
        self::assertStringContainsString('<ErrorCode>600</ErrorCode>', $bad->body);
        $other = $this->send('POST', '/autodiscover/autodiscover.xml', [], [], str_replace('http://schemas.microsoft.com/exchange/autodiscover/outlook/responseschema/2006a', 'urn:example:other:2006', self::autodiscoverBody('fred@example.com')));
        self::assertStringContainsString('<ErrorCode>601</ErrorCode>', $other->body, 'no other schema is offered by the core');
        $json = $this->send('GET', '/autodiscover/autodiscover.json/v1.0/fred@example.com', ['Protocol' => 'Nonesuch'], ['host' => 'autodiscover.example.com']);
        self::assertSame([400, 'The protocol is not one of AutodiscoverV1, Ews or Rest.'], [$json->status, json_decode($json->body, true)['ErrorMessage'] ?? null]);
    }

    /**
     * An extension's Autodiscover schema and JSON protocol (#809, #1491) are answered by the extension, only for a
     * mailbox with a protocol of that extension turned on; every other address (the protocol off, which is every
     * mailbox by default, unknown, paused, an alias) gets the answers it always got: POX error 601 and JSON 404
     * ProtocolNotSupported, and the mail server is not asked. An answer that is not of the type asked for counts as none.
     */
    public function testAnExtensionsAutodiscoverOnlyForAMailboxWithItOn(): void
    {
        $this->services->useMailboxData($mail = new FakeMailboxData());
        SampleExtension::use($this->services);
        $tenant = $this->tenant('Sync tenant');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'example.net', Actor::system());
        $directory->addMailbox($tenant, 'phone@example.net', self::MAILBOX_PASSWORD, Actor::system(), null, null, ['imap', 'smtp', SampleExtension::PROTOCOL]);
        $directory->addMailbox($tenant, 'paused@example.net', self::MAILBOX_PASSWORD, Actor::system(), null, null, ['imap', SampleExtension::PROTOCOL]);
        $directory->addMailbox($tenant, 'default@example.net', self::MAILBOX_PASSWORD, Actor::system());
        $this->db->execute("UPDATE mailboxes SET state = 'paused' WHERE address = ?", ['paused@example.net']);
        $store = $this->db->row('SELECT t.mail_store_id, m.store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.address = ?', ['phone@example.net']);
        $sync = static fn (string $address): string => str_replace('http://schemas.microsoft.com/exchange/autodiscover/outlook/responseschema/2006a', SampleExtension::SCHEMA, self::autodiscoverBody($address));
        $at = ['host' => 'autodiscover.example.net'];

        $xml = '<?xml version="1.0" encoding="utf-8"?><Autodiscover><Server>https://mail.mailkern.example/devsync</Server></Autodiscover>';
        $mail->answer('ext/devsync/autodiscover', 200, ['content_type' => 'application/xml', 'body' => $xml]);
        $on = $this->send('POST', '/autodiscover/autodiscover.xml', [], $at, $sync('Phone@Example.net'));
        self::assertSame([200, $xml, 'no-store'], [$on->status, $on->body, $on->headers['Cache-Control'] ?? null]);
        self::assertSame(['ext/devsync/autodiscover', ['tenant' => $store['mail_store_id'], 'mailbox' => $store['store_id'], 'address' => 'phone@example.net', 'host' => 'mail.mailkern.example', 'schema' => SampleExtension::SCHEMA]], end($mail->calls));

        $mail->answer('ext/devsync/autodiscover', 200, ['content_type' => 'application/json', 'body' => '{"Protocol":"DevSync","Url":"https://mail.mailkern.example/devsync"}']);
        $json = $this->send('GET', '/autodiscover/autodiscover.json/v1.0/phone@example.net', ['Protocol' => 'devsync'], $at);
        self::assertSame(200, $json->status, $json->body);
        self::assertSame(['Protocol' => 'DevSync', 'Url' => 'https://mail.mailkern.example/devsync'], json_decode($json->body, true));
        self::assertSame('no-store', $json->headers['Cache-Control'] ?? null);
        self::assertSame('DevSync', end($mail->calls)[1]['protocol'] ?? null);
        // the JSON answer asked for as XML is no answer
        $mail->answer('ext/devsync/autodiscover', 200, ['content_type' => 'application/json', 'body' => '{}']);
        self::assertStringContainsString('<ErrorCode>601</ErrorCode>', $this->send('POST', '/autodiscover/autodiscover.xml', [], $at, $sync('phone@example.net'))->body);

        $calls = count($mail->calls);
        foreach (['fred@example.com', 'default@example.net', 'paused@example.net', 'nobody@example.net'] as $address) {
            $pox = $this->send('POST', '/autodiscover/autodiscover.xml', [], $at, $sync($address));
            self::assertSame(200, $pox->status, $address);
            self::assertStringContainsString('<ErrorCode>601</ErrorCode>', $pox->body, $address);
            $no = $this->send('GET', '/autodiscover/autodiscover.json/v1.0/' . $address, ['Protocol' => 'DevSync'], $at);
            self::assertSame(404, $no->status, $address);
            self::assertSame('ProtocolNotSupported', json_decode($no->body, true)['ErrorCode'] ?? null, $address);
        }
        self::assertSame($calls, count($mail->calls), 'no mailbox with the protocol on: the mail server is not asked');
        // the outlook schema is unchanged for a mailbox with the protocol on: IMAP and SMTP
        $outlook = $this->send('POST', '/autodiscover/autodiscover.xml', [], $at, self::autodiscoverBody('phone@example.net'));
        self::assertStringContainsString('<Type>IMAP</Type>', $outlook->body);
        self::assertStringNotContainsString('devsync', $outlook->body);

        // without the extension, its schema and protocol are not known at all
        SampleExtension::use($this->services, FakeExtensionSource::none());
        self::assertSame(400, $this->send('GET', '/autodiscover/autodiscover.json/v1.0/phone@example.net', ['Protocol' => 'DevSync'], $at)->status);
        self::assertStringContainsString('<ErrorCode>601</ErrorCode>', $this->send('POST', '/autodiscover/autodiscover.xml', [], $at, $sync('phone@example.net'))->body);
    }

    public function testTheAnswersNameTheServersTheDomainsSrvRecordsName(): void
    {
        foreach ([self::SETTINGS, ['MAILSERVER_CLIENT_HOST' => 'mail.mailkern.example', 'MAILSERVER_CLIENT_IMAPS_PORT' => '1993', 'MAILSERVER_CLIENT_SUBMISSIONS_PORT' => '1465']] as $settings) {
            $this->useSettings($settings);
            $domain = $this->services->mailDomainRepository()->liveByName((int) $this->db->value('SELECT tenant_id FROM mail_domains WHERE domain = ?', ['example.com']), 'example.com');
            self::assertNotNull($domain);
            $expected = $this->services->mailDomainRecords()->expected($domain);
            [, , $imaps] = $expected['srv_imaps'];
            [, , $submissions] = $expected['srv_submissions'];

            $config = simplexml_load_string($this->send('GET', '/autoconfig/v1.1/example.com')->body);
            self::assertNotFalse($config);
            $in = $config->emailProvider->incomingServer;
            $out = $config->emailProvider->outgoingServer;
            self::assertSame($imaps, "0 1 {$in->port} {$in->hostname}.", 'IMAP: autoconfig and SRV agree');
            self::assertSame($submissions, "0 1 {$out->port} {$out->hostname}.", 'SMTP: autoconfig and SRV agree');

            $discover = simplexml_load_string($this->send('POST', '/autodiscover/autodiscover.xml', [], [], self::autodiscoverBody('fred@example.com'))->body);
            self::assertNotFalse($discover);
            $protocols = [];
            foreach ($discover->Response->Account->Protocol as $p) {
                $protocols[(string) $p->Type] = "0 1 {$p->Port} {$p->Server}.";
            }
            self::assertSame(['IMAP' => $imaps, 'SMTP' => $submissions], $protocols, 'Autodiscover and SRV agree');
        }
    }

    public function testNoAnswerCarriesASecret(): void
    {
        $answers = [
            $this->send('GET', '/autoconfig/v1.1/example.com')->body,
            $this->send('POST', '/autodiscover/autodiscover.xml', [], [], self::autodiscoverBody('fred@example.com'))->body,
        ];
        $hash = (string) $this->db->value('SELECT password_hash FROM mailboxes WHERE address = ?', ['fred@example.com']);
        foreach ($answers as $answer) {
            self::assertStringNotContainsString(self::MAILBOX_PASSWORD, $answer);
            self::assertStringNotContainsString((string) getenv('APP_KEY'), $answer);
            if ($hash !== '') {
                self::assertStringNotContainsString($hash, $answer);
            }
            self::assertDoesNotMatchRegularExpression('#<password>|<Password>|\$argon2#', $answer);
        }
    }

    public function testWithoutTheClientHostThereIsNoClientSetup(): void
    {
        $this->useSettings(['MAILSERVER_CLIENT_HOST' => '']);
        self::assertSame(404, $this->send('GET', '/autoconfig/v1.1/example.com')->status);
        self::assertSame(404, $this->send('POST', '/autodiscover/autodiscover.xml', [], [], self::autodiscoverBody('fred@example.com'))->status);
    }

    public function testABadPortStopsTheStart(): void
    {
        $this->useSettings(['MAILSERVER_CLIENT_IMAPS_PORT' => '70000'] + self::SETTINGS);
        $this->expectException(ConfigException::class);
        $this->services->clientServers();
    }

    public function testNginxHandsOnlyTheAutoconfigUrlsUnderWellKnownToTheApp(): void
    {
        $conf = (string) file_get_contents(dirname(__DIR__, 2) . '/docker/nginx/nginx.conf');
        self::assertSame(1, preg_match('/listen 8080 default_server;(.*?)\n    \}/s', $conf, $public));
        $block = $public[1];
        $exact = strpos($block, 'location = /.well-known/client-autoconfig.xml {');
        $prefix = strpos($block, 'location ^~ /.well-known/autoconfig/ {');
        self::assertNotFalse($exact);
        self::assertNotFalse($prefix);
        self::assertStringContainsString('location ~ /\. { deny all; }', $block, 'every other dotfile stays hidden');
        self::assertSame(2, substr_count($block, '/.well-known/'), 'nothing else under /.well-known/ is opened');
    }

    public function testTheDemoSettingsOfComposeLocalAreAccepted(): void
    {
        $this->useSettings(['MAILSERVER_CLIENT_HOST' => '127.0.0.1', 'MAILSERVER_CLIENT_IMAPS_PORT' => '1993', 'MAILSERVER_CLIENT_SUBMISSIONS_PORT' => '1465']);
        $servers = $this->services->clientServers();
        self::assertSame(['127.0.0.1', 1993, 1465], [$servers?->host, $servers?->imapsPort, $servers?->submissionsPort]);
        $config = simplexml_load_string($this->send('GET', '/autoconfig/v1.1/example.com', [], ['host' => '127.0.0.1:8080'])->body);
        self::assertNotFalse($config);
        self::assertSame(['127.0.0.1', '1993'], [(string) $config->emailProvider->incomingServer->hostname, (string) $config->emailProvider->incomingServer->port]);
    }
}
