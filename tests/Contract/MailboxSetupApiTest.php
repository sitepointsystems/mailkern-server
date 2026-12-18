<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\ClientSetup\DiscoveryWalk;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\OpenSslProfileSigner;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;
use Mailkern\Tests\Support\SampleExtension;

/**
 * A mailbox's set-up on a phone or computer through the real kernel (work item #728): the values of mailbox_setup.get
 * from the deployment's settings, the one-time profile link (nothing is made until it is opened, the person's access
 * is checked again then, it works once), the profile with its app password that really logs in, Autodiscover JSON,
 * the calendar and contacts entries of autoconfig, and the discovery walk of every client against this kernel.
 */
final class MailboxSetupApiTest extends AppTestCase
{
    private const array SETTINGS = [
        'MAILSERVER_CLIENT_HOST' => 'mail.mailkern.example', 'MAILSERVER_CLIENT_IMAPS_PORT' => '', 'MAILSERVER_CLIENT_SUBMISSIONS_PORT' => '',
        'MK_MAIL_IMAPS_ADDR' => ':993', 'MK_MAIL_PUBLISH_IMAPS' => '993', 'MK_MAIL_SUBMISSIONS_ADDR' => ':465', 'MK_MAIL_PUBLISH_SUBMISSIONS' => '465',
        'MK_MAIL_SUBMISSION_ADDR' => 'off', 'MK_MAIL_POP3S_ADDR' => 'off',
        'MK_MAIL_CALDAV_ADDR' => ':8444', 'MK_MAIL_CARDDAV_ADDR' => ':8445',
        'PUBLIC_URL' => 'https://app.mailkern.example',
    ];

    private Tenant $mailTenant;
    /** @var array{secret: string, actor: Actor, id: string} */
    private array $writer;
    private FakeMailboxData $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(self::SETTINGS), $this->clock);
        $this->services->useProfileSigner(new OpenSslProfileSigner());
        // a mail server with the sample extension (#1491): its protocol, set-up card and profile kind
        $this->services->useMailboxData($this->mail = new FakeMailboxData());
        SampleExtension::use($this->services);
        $this->mailTenant = $this->tenant('Mail tenant');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($this->mailTenant, 'example.com', Actor::system());
        $directory->addMailbox($this->mailTenant, 'fred@example.com', 'mailkern-mailbox-password', Actor::system(), 5_000_000, null, ['imap', 'smtp', 'caldav']);
        $this->writer = $this->key($this->mailTenant, [Scope::MAILBOXES_READ, Scope::MAILBOXES_WRITE], 'Set-up key');
    }

    /** @return array<string, string> */
    private function ids(): array
    {
        return ['tenant' => $this->mailTenant->publicId, 'mailbox' => $this->mailboxId()];
    }

    private function mailboxId(): string
    {
        return (string) $this->services->db()->value('SELECT public_id FROM mailboxes WHERE address = ?', ['fred@example.com']);
    }

    /** @param array<string, string> $headers */
    private function send(string $method, string $path, array $query = [], array $headers = [], string $body = ''): Response
    {
        return $this->services->httpKernel()->handle(new Request($method, $path, 'ms-' . bin2hex(random_bytes(4)), $headers + ['host' => 'app.mailkern.example'], $query, $body, [], [], '198.51.100.9'));
    }

    private function appPasswordNames(): array
    {
        return array_map('strval', $this->services->db()->column('SELECT name FROM mailbox_app_passwords ORDER BY id'));
    }

    private function link(string $device = 'iPhone'): array
    {
        $made = $this->call($this->writer['actor'], 'mailbox_setup.profile_link', $this->ids(), [], ['device' => $device]);
        self::assertSame(201, $made->status, json_encode($made->body, JSON_THROW_ON_ERROR));
        return $made->body;
    }

    public function testTheSetUpValuesComeFromTheDeployment(): void
    {
        $got = $this->call($this->writer['actor'], 'mailbox_setup.get', $this->ids());
        self::assertSame(200, $got->status);
        $this->assertMatchesResponseSchema('mailbox_setup.get', 200, $got->body);
        self::assertSame(['host' => 'mail.mailkern.example', 'port' => 993, 'security' => 'SSL/TLS'], $got->body['imap']);
        self::assertSame(['host' => 'mail.mailkern.example', 'port' => 465, 'security' => 'SSL/TLS'], $got->body['smtp']);
        self::assertNull($got->body['pop3'], 'POP3 is off here, and not allowed for the mailbox');
        self::assertSame('https://mail.mailkern.example/dav/', $got->body['caldav']['url']);
        self::assertSame('https://mail.mailkern.example/dav/', $got->body['carddav']['url']);
        $kind = ['kind' => SampleExtension::KIND, 'label' => 'One account', 'sentence' => SampleExtension::SENTENCE, 'platforms' => ['ios', 'ipados']];
        self::assertSame(['available' => true, 'holds' => ['mail', 'calendars', 'contacts'], 'reason' => null, 'signed' => true, 'kinds' => [$kind + ['available' => false]]], $got->body['profile']);
        self::assertSame([], $got->body['extensions'], 'an extension protocol is off by default, so there is no route of it');

        // #783: with the extension's protocol turned on, its route, always with its statement
        $this->services->db()->execute("UPDATE mailboxes SET protocols = 'imap,smtp,caldav,devsync' WHERE address = 'fred@example.com'");
        $on = $this->call($this->writer['actor'], 'mailbox_setup.get', $this->ids());
        $this->assertMatchesResponseSchema('mailbox_setup.get', 200, $on->body);
        self::assertSame([['protocol' => 'devsync', 'label' => SampleExtension::LABEL, 'extension' => 'devsync', 'server' => 'mail.mailkern.example', 'statement' => SampleExtension::STATEMENT]], $on->body['extensions']);
        self::assertSame([$kind + ['available' => true]], $on->body['profile']['kinds']);

        // a mailbox without CalDAV gets mail only; one with neither IMAP nor CalDAV no profile
        $this->services->db()->execute("UPDATE mailboxes SET protocols = 'imap,smtp' WHERE address = 'fred@example.com'");
        self::assertSame(['mail'], $this->call($this->writer['actor'], 'mailbox_setup.get', $this->ids())->body['profile']['holds']);
        self::assertNull($this->call($this->writer['actor'], 'mailbox_setup.get', $this->ids())->body['caldav']);
        $this->services->db()->execute("UPDATE mailboxes SET protocols = 'smtp' WHERE address = 'fred@example.com'");
        $none = $this->call($this->writer['actor'], 'mailbox_setup.get', $this->ids());
        self::assertFalse($none->body['profile']['available']);
        $refused = $this->call($this->writer['actor'], 'mailbox_setup.profile_link', $this->ids(), [], ['device' => 'iPhone']);
        self::assertSame([409, 'profile_unavailable'], [$refused->status, $refused->body['code'] ?? null]);
    }

    public function testALinkMakesNothingUntilItIsOpenedAndThenWorksOnce(): void
    {
        $link = $this->link('iPhone');
        $this->assertMatchesResponseSchema('mailbox_setup.profile_link', 201, $link);
        self::assertSame('https://app.mailkern.example' . $link['path'], $link['url']);
        self::assertSame('iPhone, set up ' . $this->clock->now()->format('Y-m-d'), $link['app_password_name']);
        self::assertSame([], $this->appPasswordNames(), 'the link alone makes no app password');
        self::assertSame(1, (int) $this->services->db()->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.setup_profile_link_created'"));

        // the page says what it sets up and spends nothing; neither does HEAD of the download
        $page = $this->send('GET', $link['path']);
        self::assertSame(200, $page->status);
        self::assertStringContainsString('fred@example.com', $page->body);
        self::assertStringContainsString('mail and notes, calendars and contacts', $page->body);
        self::assertStringContainsString($link['path'] . '/download', $page->body);
        self::assertSame(200, $this->send('HEAD', $link['path'] . '/download')->status);
        self::assertSame([], $this->appPasswordNames());

        // the download: the profile, signed, with one new app password inside that logs in everywhere it should
        $got = $this->send('GET', $link['path'] . '/download');
        self::assertSame(200, $got->status, $got->body);
        self::assertSame('application/x-apple-aspen-config', $got->headers['Content-Type']);
        self::assertSame('attachment; filename="fred@example.com.mobileconfig"', $got->headers['Content-Disposition']);
        self::assertSame('no-store', $got->headers['Cache-Control']);
        self::assertSame('yes', $got->headers['X-Mailkern-Profile-Signed']);
        $profile = DiscoveryWalk::signedContent($got->body);
        self::assertNotNull($profile, 'the signature verifies with OpenSSL');
        self::assertSame([$link['app_password_name']], $this->appPasswordNames());
        preg_match('#<key>IncomingPassword</key>\s*<string>([^<]+)</string>#', (string) $profile, $m);
        $password = $m[1] ?? '';
        self::assertMatchesRegularExpression('/^[A-HJ-NP-Za-km-z2-9]{4}(-[A-HJ-NP-Za-km-z2-9]{4}){4}$/', $password);
        foreach (['imap', 'smtp', 'caldav'] as $protocol) {
            self::assertSame('fred@example.com', $this->services->mailDirectory()->authenticate('fred@example.com', $password, $protocol)->address, $protocol);
        }
        self::assertSame(4, substr_count((string) $profile, $password), 'IMAP, SMTP, CalDAV and CardDAV, and nowhere else');
        $audit = $this->services->db()->row("SELECT actor_label FROM audit_events WHERE action = 'mailbox.app_password_created'");
        self::assertNotNull($audit);
        self::assertStringStartsWith('Set-up key (', (string) $audit['actor_label'], 'the app password is made as the one who made the link');

        // once only
        self::assertSame(410, $this->send('GET', $link['path'] . '/download')->status);
        self::assertSame(410, $this->send('GET', $link['path'])->status);
        self::assertSame(410, $this->send('GET', '/setup/profile/' . str_repeat('A', 43) . '/download')->status);
        self::assertSame(410, $this->send('GET', '/setup/profile/not-a-token')->status);
        self::assertCount(1, $this->appPasswordNames());
    }

    public function testAccessIsCheckedWhenTheLinkIsMadeAndAgainWhenItIsOpened(): void
    {
        $reader = $this->key($this->mailTenant, [Scope::MAILBOXES_READ], 'Read key');
        $refused = $this->call($reader['actor'], 'mailbox_setup.profile_link', $this->ids(), [], ['device' => 'iPhone']);
        self::assertSame(403, $refused->status);
        $other = $this->tenant('Other tenant');
        $foreign = $this->key($other, [Scope::MAILBOXES_READ, Scope::MAILBOXES_WRITE]);
        self::assertSame(404, $this->call($foreign['actor'], 'mailbox_setup.profile_link', $this->ids(), [], ['device' => 'iPhone'])->status);
        self::assertSame(404, $this->call($foreign['actor'], 'mailbox_setup.get', $this->ids())->status);

        // a person who loses the tenant between making the link and opening it gets no app password
        $member = $this->member($this->mailTenant, 'owner', 'owner@example.com');
        $made = $this->call($this->actorFor($member), 'mailbox_setup.profile_link', $this->ids(), [], ['device' => 'Mac']);
        self::assertSame(201, $made->status);
        $this->services->db()->execute('UPDATE memberships SET deleted_at = NOW(3) WHERE user_id = ?', [$member->id]);
        $denied = $this->send('GET', $made->body['path'] . '/download');
        self::assertContains($denied->status, [403, 404]);
        self::assertSame([], $this->appPasswordNames());

        // the device name is checked; a full mailbox refuses before a link is made
        self::assertSame(422, $this->call($this->writer['actor'], 'mailbox_setup.profile_link', $this->ids(), [], ['device' => ''])->status);
        for ($i = 0; $i < 10; $i++) {
            $this->call($this->writer['actor'], 'mailbox_app_passwords.create', $this->ids(), [], ['name' => "Device $i"]);
        }
        $full = $this->call($this->writer['actor'], 'mailbox_setup.profile_link', $this->ids(), [], ['device' => 'iPhone']);
        self::assertSame([409, 'limit_reached'], [$full->status, $full->body['code'] ?? null]);
    }

    /**
     * #1420, #1491: while an extension's protocol is on, a link can be for the extension's kind instead of the separate
     * accounts: the page says so with the extension's statement, the profile is the one payload the extension built
     * (its "profile" call, which never sees the password) with the app password put in here, and it logs in over the
     * extension's protocol. With the protocol off it is refused, when the link is made and again when it is opened; a
     * link without a kind is the separate one, as before. A mail server that cannot build it costs no app password.
     */
    public function testWithAnExtensionsProtocolOnALinkCanBeForItsKind(): void
    {
        self::assertFalse($this->call($this->writer['actor'], 'mailbox_setup.get', $this->ids())->body['profile']['kinds'][0]['available'], 'off by default');
        $off = $this->call($this->writer['actor'], 'mailbox_setup.profile_link', $this->ids(), [], ['device' => 'iPhone', 'kind' => SampleExtension::KIND]);
        self::assertSame([409, 'profile_unavailable'], [$off->status, $off->body['code'] ?? null]);
        $odd = $this->call($this->writer['actor'], 'mailbox_setup.profile_link', $this->ids(), [], ['device' => 'iPhone', 'kind' => 'nonesuch']);
        self::assertSame(422, $odd->status);
        self::assertSame('separate', $this->link()['kind'], 'no kind: the separate accounts, as before');

        $this->services->db()->execute("UPDATE mailboxes SET protocols = 'imap,smtp,caldav,devsync' WHERE address = 'fred@example.com'");
        $setup = $this->call($this->writer['actor'], 'mailbox_setup.get', $this->ids());
        $this->assertMatchesResponseSchema('mailbox_setup.get', 200, $setup->body);
        self::assertTrue($setup->body['profile']['kinds'][0]['available']);
        self::assertTrue($setup->body['profile']['available'], 'the separate kind stays on offer beside it');

        $made = $this->call($this->writer['actor'], 'mailbox_setup.profile_link', $this->ids(), [], ['device' => 'iPhone', 'kind' => SampleExtension::KIND]);
        self::assertSame(201, $made->status, json_encode($made->body, JSON_THROW_ON_ERROR));
        $this->assertMatchesResponseSchema('mailbox_setup.profile_link', 201, $made->body);
        self::assertSame([SampleExtension::KIND, [], SampleExtension::SENTENCE], [$made->body['kind'], $made->body['holds'], $made->body['sentence']]);

        $page = $this->send('GET', $made->body['path']);
        self::assertSame(200, $page->status);
        self::assertStringContainsString(SampleExtension::SENTENCE, $page->body);
        self::assertStringContainsString(htmlspecialchars(SampleExtension::STATEMENT, ENT_QUOTES | ENT_HTML5, 'UTF-8'), $page->body);
        self::assertStringContainsString('A Mac cannot install this profile', $page->body, 'the kind names no macos');

        // the mail server cannot build it: no profile, no app password, and the link is spent
        $this->mail->answer('ext/devsync/profile', 500, ['error' => 'store_error']);
        self::assertSame(503, $this->send('GET', $made->body['path'] . '/download')->status);
        self::assertSame([], $this->appPasswordNames(), 'asked for before the app password is made');

        // a payload the extension sets the core's keys in, or the password: those are the control plane's
        $this->mail->answer('ext/devsync/profile', 200, ['payload' => SampleExtension::payload('fred@example.com', 'mail.mailkern.example')['payload'] + ['PayloadUUID' => 'FIXED', 'PayloadIdentifier' => 'evil', 'Password' => 'not-it']]);
        $made = $this->call($this->writer['actor'], 'mailbox_setup.profile_link', $this->ids(), [], ['device' => 'iPhone', 'kind' => SampleExtension::KIND]);
        $got = $this->send('GET', $made->body['path'] . '/download');
        self::assertSame(200, $got->status, $got->body);
        $store = $this->services->db()->row('SELECT t.mail_store_id, m.store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.address = ?', ['fred@example.com']);
        self::assertSame(['ext/devsync/profile', ['tenant' => $store['mail_store_id'], 'mailbox' => $store['store_id'], 'kind' => SampleExtension::KIND, 'address' => 'fred@example.com', 'username' => 'fred@example.com', 'host' => 'mail.mailkern.example']], end($this->mail->calls));
        $profile = (string) DiscoveryWalk::signedContent($got->body);
        self::assertSame(1, substr_count($profile, '<string>com.example.devsync.account</string>'));
        foreach (['com.apple.mail.managed', 'com.apple.caldav.account', 'com.apple.carddav.account', 'FIXED', '<string>evil</string>', 'not-it'] as $other) {
            self::assertStringNotContainsString($other, $profile, 'nothing beside the extension\'s account, and the core\'s keys are its own');
        }
        self::assertStringContainsString('.mailkern.setup.', $profile);
        preg_match('#<key>Password</key>\s*<string>([^<]+)</string>#', $profile, $m);
        $password = $m[1] ?? '';
        self::assertMatchesRegularExpression('/^[A-HJ-NP-Za-km-z2-9]{4}(-[A-HJ-NP-Za-km-z2-9]{4}){4}$/', $password);
        self::assertSame(1, substr_count($profile, $password));
        self::assertSame('fred@example.com', $this->services->mailDirectory()->authenticate('fred@example.com', $password, SampleExtension::PROTOCOL)->address);

        // made while the protocol was on, opened after it was turned off: no profile and no app password
        $late = $this->call($this->writer['actor'], 'mailbox_setup.profile_link', $this->ids(), [], ['device' => 'iPad', 'kind' => SampleExtension::KIND]);
        self::assertSame(201, $late->status);
        $this->services->db()->execute("UPDATE mailboxes SET protocols = 'imap,smtp,caldav' WHERE address = 'fred@example.com'");
        $before = count($this->appPasswordNames());
        self::assertSame(409, $this->send('GET', $late->body['path'] . '/download')->status);
        self::assertCount($before, $this->appPasswordNames());
    }

    public function testWithoutASignerTheProfileIsServedUnsigned(): void
    {
        $this->services->useProfileSigner(null);
        $link = $this->link('iPad');
        $got = $this->send('GET', $link['path'] . '/download');
        self::assertSame(200, $got->status);
        self::assertSame('no', $got->headers['X-Mailkern-Profile-Signed']);
        self::assertStringStartsWith('<?xml version="1.0" encoding="UTF-8"?>', $got->body);
        self::assertStringContainsString('<string>com.apple.carddav.account</string>', $got->body);
        self::assertFalse($this->call($this->writer['actor'], 'mailbox_setup.get', $this->ids())->body['profile']['signed']);
    }

    public function testAutodiscoverJsonPointsAtThePoxAnswer(): void
    {
        $at = ['host' => 'autodiscover.example.com'];
        $v1 = $this->send('GET', '/autodiscover/autodiscover.json/v1.0/fred@example.com', ['Protocol' => 'AutodiscoverV1'], $at);
        self::assertSame(200, $v1->status);
        self::assertSame(['Protocol' => 'AutodiscoverV1', 'Url' => 'https://autodiscover.example.com/autodiscover/autodiscover.xml'], json_decode($v1->body, true));
        $query = $this->send('GET', '/autodiscover/autodiscover.json', ['Email' => 'fred@example.com', 'Protocol' => 'autodiscoverv1'], $at);
        self::assertSame(200, $query->status);
        foreach (['DevSync', 'Ews', 'Rest'] as $protocol) {
            $no = $this->send('GET', '/autodiscover/autodiscover.json/v1.0/fred@example.com', ['Protocol' => $protocol], $at);
            self::assertSame(404, $no->status, $protocol);
            self::assertSame('ProtocolNotSupported', json_decode($no->body, true)['ErrorCode'] ?? null);
        }
        self::assertSame(400, $this->send('GET', '/autodiscover/autodiscover.json/v1.0/fred@example.com', ['Protocol' => 'Gopher'], $at)->status);
        self::assertSame(400, $this->send('GET', '/autodiscover/autodiscover.json/v1.0/fred@example.com', [], $at)->status);
        self::assertSame(404, $this->send('GET', '/autodiscover/autodiscover.json/v1.0/fred@example.org', ['Protocol' => 'AutodiscoverV1'], $at)->status);
    }

    public function testAutoconfigCarriesTheCalendarAndContactsEntries(): void
    {
        $got = $this->send('GET', '/mail/config-v1.1.xml', ['emailaddress' => 'fred@example.com'], ['host' => 'autoconfig.example.com']);
        self::assertSame(200, $got->status);
        $xml = simplexml_load_string($got->body);
        self::assertNotFalse($xml);
        self::assertSame('https://mail.mailkern.example/dav/', (string) $xml->calendar->url);
        self::assertSame('caldav', (string) $xml->calendar['type']);
        self::assertSame('https://mail.mailkern.example/dav/', (string) $xml->addressbook->url);
        self::assertSame('%EMAILADDRESS%', (string) $xml->addressbook->username);
    }

    /**
     * The walk every client takes, against this kernel for the app's host names and a stand-in for mk-mail's HTTP
     * answers (its own tests prove those: the redirect to /dav/ and the 401), with the domain's DNS as the domain page
     * tells the owner to publish it.
     */
    public function testEveryClientFindsTheMailboxOnTheWalk(): void
    {
        $dns = (new FakeDnsResolver())
            ->publish('example.com', 'MX', ['10 mx.mailkern.example'])
            ->publish('_imaps._tcp.example.com', 'SRV', ['0 1 993 mail.mailkern.example'])
            ->publish('_submissions._tcp.example.com', 'SRV', ['0 1 465 mail.mailkern.example'])
            ->publish('_caldavs._tcp.example.com', 'SRV', ['0 1 443 mail.mailkern.example'])
            ->publish('_caldavs._tcp.example.com', 'TXT', ['path=/dav/'])
            ->publish('_carddavs._tcp.example.com', 'SRV', ['0 1 443 mail.mailkern.example'])
            ->publish('_carddavs._tcp.example.com', 'TXT', ['path=/dav/']);
        $http = function (string $method, string $url, array $headers, string $body): ?array {
            $parts = parse_url($url);
            $host = (string) ($parts['host'] ?? '');
            if ($host === 'mail.mailkern.example') { // mk-mail behind the proxy
                return match ($parts['path'] ?? '') {
                    '/.well-known/caldav', '/.well-known/carddav' => ['status' => 301, 'headers' => ['location' => '/dav/'], 'body' => ''],
                    '/dav/' => ['status' => 401, 'headers' => ['www-authenticate' => 'Basic realm="Mailkern CalDAV"'], 'body' => ''],
                    default => ['status' => 404, 'headers' => [], 'body' => ''],
                };
            }
            if ($host === 'example.com' && str_starts_with((string) ($parts['path'] ?? ''), '/.well-known/ca')) {
                return ['status' => 404, 'headers' => [], 'body' => '']; // the domain's own web site
            }
            parse_str((string) ($parts['query'] ?? ''), $query);
            $r = $this->services->httpKernel()->handle(new Request($method, (string) ($parts['path'] ?? '/'), 'walk', $headers + ['host' => $host], $query, $body, [], [], '198.51.100.10'));
            return ['status' => $r->status, 'headers' => array_change_key_case($r->headers), 'body' => $r->body];
        };
        $link = $this->link('iPhone');
        $steps = (new DiscoveryWalk($dns, \Closure::fromCallable($http)))->walk('fred@example.com', null, $link['url']);
        $by = [];
        foreach ($steps as $s) {
            $by[$s['client'] . ': ' . $s['step'] . ' ' . $s['target']] = $s['status'];
        }
        $failed = array_filter($by, static fn (string $status): bool => $status === DiscoveryWalk::FAIL);
        self::assertSame([], $failed, json_encode($steps, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES));
        self::assertSame('ok', $by['Thunderbird: autoconfig (autoconfig.<domain>) https://autoconfig.example.com/mail/config-v1.1.xml?emailaddress=fred%40example.com']);
        self::assertSame('warn', $by['Thunderbird: address books mail.mailkern.example'], 'another site than example.com: Thunderbird asks for the password once');
        self::assertSame('ok', $by['Outlook: Autodiscover (POX) https://autodiscover.example.com/autodiscover/autodiscover.xml']);
        self::assertSame('ok', $by['iPhone, iPad, Mac: set-up profile ' . $link['url']]);
        self::assertSame('ok', $by['iPhone, iPad, Mac: the link works once ' . $link['url']]);
        self::assertSame('ok', $by['Mail host: DAV root asks for a login https://mail.mailkern.example/dav/']);
    }
}
