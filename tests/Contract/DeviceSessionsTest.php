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
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\Mailbox;
use Mailkern\MailServer\MailboxWebSessions;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The Mailkern apps stay signed in (work item #1648, plan #1647 S1): a session signed in with an app's platform is a
 * device session, which time never ends; a browser session never becomes one (#1774); devices are counted apart from
 * browser sessions; the owner lists and signs out sessions, a tenant member or operator signs a mailbox's devices out;
 * a password change still ends them.
 */
final class DeviceSessionsTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string MAILBOX_PW = 'mailkern-mailbox-password';

    private OpenApi $internalSpec;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $this->internalSpec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
    }

    private function internal(string $path, mixed $body): Response
    {
        $h = ['authorization' => 'Bearer ' . self::TOKEN, 'content-type' => 'application/json'];
        return $this->services->httpKernel()->handle(new Request('POST', $path, 'int-' . bin2hex(random_bytes(4)), $h, [], json_encode($body, JSON_THROW_ON_ERROR), [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }

    /** @return array{tenant: Tenant, mailbox: Mailbox} */
    private function setUpMailbox(): array
    {
        $tenant = $this->tenant('Device tenant');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'mail.example.com', Actor::system());
        $mailbox = $directory->addMailbox($tenant, 'one@mail.example.com', self::MAILBOX_PW, Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
        return ['tenant' => $tenant, 'mailbox' => $mailbox];
    }

    private function assertMatches(string $operationId, int $status, string $body): void
    {
        $op = $this->internalSpec->operation($operationId);
        $errors = (new SchemaValidator())->errors(json_decode($body, false, 512, JSON_THROW_ON_ERROR), $op->responses[(string) $status] ?? []);
        self::assertSame([], $errors, "$operationId $status: " . json_encode($errors) . " $body");
    }

    /** @param array<string, string> $client platform and device_name, none for a browser */
    private function webSignIn(array $client = []): Response
    {
        return $this->internal('/internal/v1/web-sessions', ['username' => 'one@mail.example.com', 'password' => self::MAILBOX_PW, 'remote_ip' => '192.0.2.7'] + $client);
    }

    private function check(string $token, ?string $platform = null): Response
    {
        return $this->internal('/internal/v1/web-sessions/check', ['token' => $token] + ($platform === null ? [] : ['platform' => $platform]));
    }

    private function token(Response $r): string
    {
        self::assertSame(201, $r->status, $r->body);
        return (string) $r->data()['token'];
    }

    public function testADeviceSessionIsNeverEndedByTimeAndABrowserSessionStillIs(): void
    {
        $this->setUpMailbox();
        $signIn = $this->webSignIn(['platform' => 'ios', 'device_name' => 'Lisa’s iPhone']);
        $this->assertMatches('internalWebSignIn', 201, $signIn->body);
        self::assertSame('device', $signIn->data()['session']['kind']);
        self::assertSame(MailboxWebSessions::DEVICE_COOKIE_SECONDS, $signIn->data()['session']['idle_seconds']);
        $device = $this->token($signIn);
        $browser = $this->token($this->webSignIn());

        $this->clock->advance('PT13H');
        $check = $this->check($device, 'ios');
        self::assertSame(200, $check->status, 'a device 13 hours unused is live');
        $this->assertMatches('internalWebSessionCheck', 200, $check->body);
        self::assertSame('device', $check->data()['session']['kind']);
        self::assertSame(401, $this->check($browser)->status, 'a browser 13 hours unused has ended, as before');

        $this->clock->advance('P15D');
        self::assertSame(200, $this->check($device)->status, 'a device is live 15 days after its sign-in, even unused');
        $this->clock->advance('P400D');
        self::assertSame(200, $this->check($device)->status, 'and after more than a year');

        // the hourly prune job leaves devices alone
        $this->services->mailboxWebSessions()->deleteEnded();
        self::assertSame(200, $this->check($device)->status);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM mailbox_web_sessions WHERE kind = 'device' AND platform = 'ios' AND device_name = 'Lisa’s iPhone'"));
    }

    /** #1774: any client can write an app's marker, so a stolen browser cookie must not get a session without an end. */
    public function testALiveBrowserSessionCheckedByAnAppStaysABrowserSession(): void
    {
        $this->setUpMailbox();
        $signIn = $this->webSignIn();
        $token = $this->token($signIn);
        $end = $signIn->data()['session']['expires_at'];

        // checked by an app every 11 hours: never idle, and still a browser session with the end of its sign-in
        for ($hours = 11; $hours < 14 * 24; $hours += 11) {
            $this->clock->advance('PT11H');
            $check = $this->check($token, 'android');
            self::assertSame(200, $check->status, "after $hours hours");
            self::assertSame(['browser', $end, MailboxWebSessions::IDLE_SECONDS], [$check->data()['session']['kind'], $check->data()['session']['expires_at'], $check->data()['session']['idle_seconds']]);
        }
        $this->clock->advance('PT11H');
        self::assertSame(401, $this->check($token, 'android')->status, 'ended 14 days after its sign-in, however much an app checked it');

        // 12 hours idle ends it too
        $idle = $this->token($this->webSignIn());
        self::assertSame(200, $this->check($idle, 'android')->status);
        $this->clock->advance('PT13H');
        self::assertSame(401, $this->check($idle, 'android')->status);
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM mailbox_web_sessions WHERE kind = 'device'"));
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.web_session_became_device'"));

        // a platform not in the marker's form is refused, as before
        $browser = $this->token($this->webSignIn());
        self::assertSame(422, $this->check($browser, 'iOS App')->status);
        self::assertSame('browser', $this->check($browser)->data()['session']['kind']);
    }

    /** #1774: an app that was signed in before it had the marker is asked for the password once, and then stays signed in. */
    public function testAnAppWhoseBrowserSessionEndedSignsInOnceAndIsADevice(): void
    {
        $this->setUpMailbox();
        $old = $this->token($this->webSignIn());
        $this->clock->advance('PT13H');
        self::assertSame(401, $this->check($old, 'windows')->status);

        $signIn = $this->webSignIn(['platform' => 'windows']);
        self::assertSame('device', $signIn->data()['session']['kind']);
        $device = $this->token($signIn);
        $this->clock->advance('P20D');
        self::assertSame(200, $this->check($device)->status);
        self::assertSame(401, $this->check($old, 'windows')->status, 'the old one stays ended');
    }

    public function testDevicesAndBrowsersAreCountedApart(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $devices = [];
        for ($i = 0; $i < MailboxWebSessions::MAX_DEVICES; $i++) {
            $devices[] = $this->token($this->webSignIn(['platform' => 'windows']));
            $this->clock->advance('PT1M');
        }
        // 21 browser sign-ins: the browsers make room among themselves, never by ending a device
        for ($i = 0; $i <= MailboxWebSessions::MAX_PER_MAILBOX; $i++) {
            $this->webSignIn();
        }
        foreach ($devices as $n => $d) {
            self::assertSame(200, $this->check($d)->status, "device $n");
        }
        self::assertSame(MailboxWebSessions::MAX_PER_MAILBOX, (int) $this->db->value("SELECT COUNT(*) FROM mailbox_web_sessions WHERE mailbox_id = ? AND kind = 'browser'", [$mailbox->id]));

        // a 21st device ends the device used longest ago: an hour on, every device but the second is used again
        $this->clock->advance('PT1H');
        foreach ($devices as $n => $d) {
            if ($n !== 1) {
                self::assertSame(200, $this->check($d)->status, "device $n used again");
            }
        }
        $this->webSignIn(['platform' => 'macos']);
        self::assertSame(200, $this->check($devices[0])->status, 'the first device, used since, is kept');
        self::assertSame(401, $this->check($devices[1])->status, 'used longest ago, so ended');
        self::assertSame(MailboxWebSessions::MAX_DEVICES, (int) $this->db->value("SELECT COUNT(*) FROM mailbox_web_sessions WHERE mailbox_id = ? AND kind = 'device'", [$mailbox->id]));
    }

    public function testTheOwnerListsAndSignsOutSessions(): void
    {
        $this->setUpMailbox();
        $phone = $this->token($this->webSignIn(['platform' => 'ios', 'device_name' => 'Phone']));
        $laptop = $this->token($this->webSignIn(['platform' => 'linux']));
        $browser = $this->token($this->webSignIn());

        $list = $this->internal('/internal/v1/web-sessions/list', ['token' => $browser]);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatches('internalWebSessions', 200, $list->body);
        $sessions = $list->data()['sessions'];
        self::assertSame(['device', 'device', 'browser'], array_column($sessions, 'kind'));
        self::assertSame([false, false, true], array_column($sessions, 'current'));
        self::assertSame(['Phone'], array_values(array_filter(array_column($sessions, 'device_name'))));
        self::assertStringNotContainsString($phone, $list->body);
        self::assertStringNotContainsString(hash('sha256', $phone), $list->body);

        // the phone is lost: signed out from the browser, and its next check is a 401
        $phoneId = (string) $sessions[array_search('Phone', array_column($sessions, 'device_name'), true)]['id'];
        self::assertSame(204, $this->internal('/internal/v1/web-sessions/end', ['token' => $browser, 'id' => $phoneId])->status);
        self::assertSame(401, $this->check($phone)->status);
        self::assertSame(200, $this->check($laptop)->status);
        self::assertSame(404, $this->internal('/internal/v1/web-sessions/end', ['token' => $browser, 'id' => $phoneId])->status, 'gone already');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.web_session_ended'"));
    }

    public function testAnotherMailboxsSessionCannotBeSignedOut(): void
    {
        ['tenant' => $tenant] = $this->setUpMailbox();
        $this->services->mailDirectory()->addMailbox($tenant, 'two@mail.example.com', self::MAILBOX_PW, Actor::system(), 5_000_000, null, ['jmap']);
        $two = $this->internal('/internal/v1/web-sessions', ['username' => 'two@mail.example.com', 'password' => self::MAILBOX_PW, 'platform' => 'ios']);
        $twoToken = (string) $two->data()['token'];
        $twoId = (string) $two->data()['session']['id'];
        $one = $this->token($this->webSignIn());
        self::assertSame(404, $this->internal('/internal/v1/web-sessions/end', ['token' => $one, 'id' => $twoId])->status);
        self::assertSame(200, $this->check($twoToken)->status);
    }

    public function testAPasswordChangeEndsDevicesToo(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $device = $this->token($this->webSignIn(['platform' => 'ios']));
        $browser = $this->token($this->webSignIn());
        $changed = $this->internal('/internal/v1/web-sessions/password', ['token' => $browser, 'current_password' => self::MAILBOX_PW, 'new_password' => 'a-new-mailbox-password-2026']);
        self::assertSame(200, $changed->status, $changed->body);
        self::assertSame(1, $changed->data()['web_sessions_ended']);
        self::assertSame(401, $this->check($device)->status);

        // by a tenant member or operator: every session, devices included
        $device = $this->token($this->internal('/internal/v1/web-sessions', ['username' => 'one@mail.example.com', 'password' => 'a-new-mailbox-password-2026', 'platform' => 'ios']));
        $version = (int) $this->db->value('SELECT version FROM mailboxes WHERE id = ?', [$mailbox->id]);
        $this->services->mailboxService()->update($this->operatorActor(), $tenant->publicId, $mailbox->publicId, $version, ['password' => 'another-mailbox-password-2026']);
        self::assertSame(401, $this->check($device)->status);
    }

    public function testATenantMemberOrOperatorSignsAMailboxsDevicesOut(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $phone = $this->token($this->webSignIn(['platform' => 'ios', 'device_name' => 'Phone']));
        $desktop = $this->token($this->webSignIn(['platform' => 'windows']));
        $browser = $this->token($this->webSignIn());
        $operator = $this->operatorActor();
        $ids = ['tenant' => $tenant->publicId, 'mailbox' => $mailbox->publicId];

        $list = $this->call($operator, 'mailbox_devices.list', $ids);
        self::assertSame(200, $list->status);
        $this->assertMatchesResponseSchema('mailbox_devices.list', 200, $list->body);
        $devices = $list->body['data'] ?? [];
        self::assertCount(2, $devices, 'devices only, no browser session');
        self::assertEqualsCanonicalizing(['windows', 'ios'], array_column($devices, 'platform'));

        // one device
        $phoneId = (string) $devices[array_search('ios', array_column($devices, 'platform'), true)]['id'];
        self::assertSame(204, $this->call($operator, 'mailbox_devices.sign_out', $ids + ['device' => $phoneId])->status);
        self::assertSame(401, $this->check($phone)->status);
        self::assertSame(200, $this->check($desktop)->status);
        $gone = $this->call($operator, 'mailbox_devices.sign_out', $ids + ['device' => $phoneId]);
        self::assertSame([404, 'not_found'], [$gone->status, $gone->body['code'] ?? null]);

        // all of them; the browser session stays
        $all = $this->call($operator, 'mailbox_devices.sign_out_all', $ids);
        $this->assertMatchesResponseSchema('mailbox_devices.sign_out_all', 200, $all->body);
        self::assertSame(1, $all->body['signed_out'] ?? null);
        self::assertSame(401, $this->check($desktop)->status);
        self::assertSame(200, $this->check($browser)->status);
        self::assertSame(0, $this->call($operator, 'mailbox_devices.sign_out_all', $ids)->body['signed_out'] ?? null, 'none left is no error');
        self::assertSame(2, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.devices_signed_out'"));

        // a browser session's id is not a device
        $browserId = (string) $this->db->value("SELECT public_id FROM mailbox_web_sessions WHERE kind = 'browser'");
        $notDevice = $this->call($operator, 'mailbox_devices.sign_out', $ids + ['device' => $browserId]);
        self::assertSame([404, 'not_found'], [$notDevice->status, $notDevice->body['code'] ?? null]);
        self::assertSame(200, $this->check($browser)->status);

        // a member of another tenant reaches nothing
        $stranger = $this->actorFor($this->member($this->tenant('Other tenant'), 'owner'));
        self::assertContains($this->call($stranger, 'mailbox_devices.list', $ids)->status, [403, 404], 'another tenant must not list these devices');
        self::assertContains($this->call($stranger, 'mailbox_devices.sign_out_all', $ids)->status, [403, 404], 'nor sign them out');
        self::assertSame(200, $this->check($browser)->status);
    }
}
