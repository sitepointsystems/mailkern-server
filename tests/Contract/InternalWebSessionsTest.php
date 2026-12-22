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
 * A mailbox owner's browser sign-in through the internal API (work item #687; openapi/internal.yaml, the
 * /internal/v1/web-sessions calls; docs/MAILSERVER.md section 7, "Browser sign-in"): only the mailbox's own password
 * signs in, the token is never stored or echoed, a session ends when it should, and the owner changes the password
 * and manages app passwords with it.
 */
final class InternalWebSessionsTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string MAILBOX_PW = 'mailkern-mailbox-password';

    private OpenApi $spec;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $this->spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
    }

    /** @param array<string, string> $headers */
    private function internal(string $path, mixed $body, array $headers = []): Response
    {
        $h = array_change_key_case($headers) + ['authorization' => 'Bearer ' . self::TOKEN, 'content-type' => 'application/json'];
        $raw = is_string($body) ? $body : json_encode($body, JSON_THROW_ON_ERROR);
        return $this->services->httpKernel()->handle(new Request('POST', $path, 'int-' . bin2hex(random_bytes(4)), $h, [], $raw, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }

    /** @return array{tenant: Tenant, mailbox: Mailbox} */
    private function setUpMailbox(): array
    {
        $tenant = $this->tenant('Web tenant');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'mail.example.com', Actor::system());
        $mailbox = $directory->addMailbox($tenant, 'one@mail.example.com', self::MAILBOX_PW, Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
        return ['tenant' => $tenant, 'mailbox' => $mailbox];
    }

    private function assertMatches(string $operationId, int $status, string $body): void
    {
        $op = $this->spec->operation($operationId);
        self::assertArrayHasKey((string) $status, $op->responses, "$operationId does not describe $status");
        $errors = (new SchemaValidator())->errors(json_decode($body, false, 512, JSON_THROW_ON_ERROR), $op->responses[(string) $status] ?? []);
        self::assertSame([], $errors, "$operationId $status: " . json_encode($errors) . " $body");
    }

    private function webSignIn(string $user = 'one@mail.example.com', string $password = self::MAILBOX_PW): Response
    {
        return $this->internal('/internal/v1/web-sessions', ['username' => $user, 'password' => $password, 'remote_ip' => '192.0.2.7']);
    }

    private function webCheck(string $token): Response
    {
        return $this->internal('/internal/v1/web-sessions/check', ['token' => $token]);
    }

    public function testOnlyTheMailboxsOwnPasswordSignsIn(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $ok = $this->webSignIn('ONE@mail.example.com');
        self::assertSame(201, $ok->status, $ok->body);
        $this->assertMatches('internalWebSignIn', 201, $ok->body);
        $token = (string) $ok->data()['token'];
        self::assertMatchesRegularExpression(MailboxWebSessions::TOKEN_PATTERN, $token);
        self::assertSame($mailbox->storeId, $ok->data()['mailbox']['store']['mailbox']);
        self::assertSame(MailboxWebSessions::IDLE_SECONDS, $ok->data()['session']['idle_seconds']);
        self::assertNotSame($token, $this->webSignIn()->data()['token'], 'every sign-in makes a new token');

        // only the token's SHA-256 is kept, and no token or password is in the audit trail
        self::assertSame(hash('sha256', $token), $this->db->value('SELECT token_hash FROM mailbox_web_sessions WHERE public_id = ?', [$ok->data()['session']['id']]));
        $audit = (string) $this->db->value("SELECT GROUP_CONCAT(detail) FROM audit_events WHERE action = 'mailbox.web_signed_in'");
        self::assertStringContainsString((string) $ok->data()['session']['id'], $audit);
        self::assertStringNotContainsString(substr($token, 4), $audit);
        self::assertStringNotContainsString(self::MAILBOX_PW, $audit);

        // an app password does not sign in to the browser, though it logs in over JMAP
        $app = $this->services->mailboxAppPasswordService()->create($this->operatorActor(), $tenant->publicId, $mailbox->publicId, ['name' => 'Phone']);
        $byApp = $this->webSignIn('one@mail.example.com', $app['password']);
        self::assertSame(401, $byApp->status);
        self::assertSame(200, $this->internal('/internal/v1/auth', ['username' => 'one@mail.example.com', 'password' => $app['password'], 'protocol' => 'jmap'])->status);

        // a wrong password and an unknown address get the same answer
        $wrong = $this->webSignIn('one@mail.example.com', 'mailkern-not-the-password');
        self::assertSame(401, $wrong->status);
        self::assertSame($wrong->body, $this->webSignIn('nobody@mail.example.com')->body);
        self::assertSame($wrong->body, $byApp->body);
        $this->assertMatches('internalWebSignIn', 401, $wrong->body);

        // only the right password learns what keeps the mailbox out
        $this->db->execute("UPDATE mailboxes SET state = 'paused' WHERE id = ?", [$mailbox->id]);
        self::assertSame([403, 'mailbox_paused'], [$this->webSignIn()->status, $this->webSignIn()->data()['code']]);
        self::assertSame(401, $this->webSignIn('one@mail.example.com', 'mailkern-not-the-password')->status);
        $this->db->execute("UPDATE mailboxes SET state = 'active' WHERE id = ?", [$mailbox->id]);
        $this->services->mailDirectory()->addMailbox($tenant, 'nojmap@mail.example.com', self::MAILBOX_PW, Actor::system(), 5_000_000, null, ['imap']);
        $refused = $this->webSignIn('nojmap@mail.example.com');
        self::assertSame([403, 'protocol_not_allowed'], [$refused->status, $refused->data()['code']]);
        $this->assertMatches('internalWebSignIn', 403, $refused->body);
    }

    public function testCheckAndSignOut(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $token = (string) $this->webSignIn()->data()['token'];
        $live = $this->webCheck($token);
        self::assertSame(200, $live->status, $live->body);
        $this->assertMatches('internalWebSessionCheck', 200, $live->body);
        self::assertSame('one@mail.example.com', $live->data()['mailbox']['address']);

        foreach (['mks_' . str_repeat('0', 64), 'not-a-token', substr($token, 0, -1) . 'x'] as $bad) {
            $r = $this->webCheck($bad);
            self::assertSame(401, $r->status, $bad);
            $this->assertMatches('internalWebSessionCheck', 401, $r->body);
        }

        // paused: refused while paused, the session stays
        $this->db->execute("UPDATE mailboxes SET state = 'paused' WHERE id = ?", [$mailbox->id]);
        self::assertSame([403, 'mailbox_paused'], [$this->webCheck($token)->status, $this->webCheck($token)->data()['code']]);
        $this->db->execute("UPDATE mailboxes SET state = 'active' WHERE id = ?", [$mailbox->id]);
        $this->db->execute("UPDATE tenants SET status = 'suspended' WHERE id = ?", [$mailbox->tenantId]);
        self::assertSame('tenant_suspended', $this->webCheck($token)->data()['code']);
        $this->db->execute("UPDATE tenants SET status = 'active' WHERE id = ?", [$mailbox->tenantId]);
        $this->db->execute("UPDATE mailboxes SET protocols = 'imap' WHERE id = ?", [$mailbox->id]);
        self::assertSame('protocol_not_allowed', $this->webCheck($token)->data()['code']);
        $this->db->execute("UPDATE mailboxes SET protocols = 'imap,jmap' WHERE id = ?", [$mailbox->id]);
        self::assertSame(200, $this->webCheck($token)->status);

        $out = $this->internal('/internal/v1/web-sessions/sign-out', ['token' => $token]);
        self::assertSame(204, $out->status);
        self::assertSame(401, $this->webCheck($token)->status);
        self::assertSame(204, $this->internal('/internal/v1/web-sessions/sign-out', ['token' => $token])->status, 'twice is no error');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_web_sessions'));
    }

    public function testASessionEndsWhenItShould(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();

        // idle: 12 hours without a check
        $idle = (string) $this->webSignIn()->data()['token'];
        $this->clock->advance('PT11H59M');
        self::assertSame(200, $this->webCheck($idle)->status, 'used within 12 hours');
        $this->clock->advance('PT11H59M');
        self::assertSame(200, $this->webCheck($idle)->status, 'each use starts the 12 hours again');
        $this->clock->advance('PT12H1M');
        self::assertSame(401, $this->webCheck($idle)->status);

        // at most 14 days, however often it is used
        $old = (string) $this->webSignIn()->data()['token'];
        for ($i = 0; $i < 28; $i++) {
            $this->clock->advance('PT11H59M');
            self::assertSame(200, $this->webCheck($old)->status, "in use, check $i");
        }
        $this->clock->advance('PT1H');
        self::assertSame(401, $this->webCheck($old)->status, 'more than 14 days after the sign-in');

        // a 21st session ends the oldest
        $first = (string) $this->webSignIn()->data()['token'];
        for ($i = 1; $i < MailboxWebSessions::MAX_PER_MAILBOX; $i++) {
            $this->webSignIn();
        }
        self::assertSame(200, $this->webCheck($first)->status);
        $this->webSignIn();
        self::assertSame(401, $this->webCheck($first)->status);
        self::assertSame(MailboxWebSessions::MAX_PER_MAILBOX, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_web_sessions WHERE mailbox_id = ?', [$mailbox->id]));

        // a deleted mailbox: refused, and its sessions go
        $token = (string) $this->webSignIn()->data()['token'];
        $this->services->mailboxService()->delete($this->operatorActor(), $tenant->publicId, $mailbox->publicId);
        self::assertSame(401, $this->webCheck($token)->status);

        // the hourly prune job removes ended ones
        $this->clock->advance('PT13H');
        self::assertGreaterThan(0, $this->services->mailboxWebSessions()->deleteEnded());
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_web_sessions'));
    }

    public function testTheOwnerChangesThePassword(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $mine = (string) $this->webSignIn()->data()['token'];
        $other = (string) $this->webSignIn()->data()['token'];
        $change = fn (string $current, string $new, string $token = ''): Response => $this->internal('/internal/v1/web-sessions/password', ['token' => $token ?: $mine, 'current_password' => $current, 'new_password' => $new]);

        $wrong = $change('mailkern-not-the-password', 'mailkern-a-new-long-password');
        self::assertSame(422, $wrong->status, $wrong->body);
        self::assertSame('/current_password', $wrong->data()['errors'][0]['pointer']);
        $this->assertMatches('internalWebPassword', 422, $wrong->body);
        self::assertStringNotContainsString('mailkern-a-new-long-password', $wrong->body);

        $weak = $change(self::MAILBOX_PW, 'short');
        self::assertSame(422, $weak->status);
        self::assertSame('/new_password', $weak->data()['errors'][0]['pointer']);
        self::assertStringNotContainsString('short', strtolower((string) json_encode(array_column($weak->data()['errors'], 'pointer'))));
        self::assertSame(200, $this->webCheck($other)->status, 'nothing changed yet');

        $ok = $change(self::MAILBOX_PW, 'mailkern-a-new-long-password');
        self::assertSame(200, $ok->status, $ok->body);
        $this->assertMatches('internalWebPassword', 200, $ok->body);
        self::assertSame(['web_sessions_ended' => 1], $ok->data());
        self::assertSame(200, $this->webCheck($mine)->status, 'this session stays');
        self::assertSame(401, $this->webCheck($other)->status, 'every other session ends');
        self::assertSame(401, $this->webSignIn()->status, 'the old password no longer signs in');
        self::assertSame(201, $this->webSignIn('one@mail.example.com', 'mailkern-a-new-long-password')->status);
        self::assertSame(401, $change('mailkern-a-new-long-password', 'mailkern-another-password', 'mks_' . str_repeat('a', 64))->status, 'no session, no change');

        $audit = (string) $this->db->value("SELECT GROUP_CONCAT(detail) FROM audit_events WHERE action = 'mailbox.updated'");
        self::assertStringContainsString('"by":"owner"', $audit);
        self::assertStringNotContainsString('mailkern-a-new-long-password', $audit);
        self::assertStringNotContainsString(self::MAILBOX_PW, $audit);

        // a password set by a tenant member or an operator ends every session, this one too
        $record = $this->services->mailboxService()->get($this->operatorActor(), $tenant->publicId, $mailbox->publicId);
        $this->services->mailboxService()->update($this->operatorActor(), $tenant->publicId, $mailbox->publicId, $record->version, ['password' => 'mailkern-set-by-the-admin']);
        self::assertSame(401, $this->webCheck($mine)->status);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_web_sessions'));
    }

    public function testTheOwnerManagesAppPasswords(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $token = (string) $this->webSignIn()->data()['token'];
        $list = fn (): Response => $this->internal('/internal/v1/web-sessions/app-passwords/list', ['token' => $token]);

        $empty = $list();
        self::assertSame(200, $empty->status, $empty->body);
        self::assertSame(['app_passwords' => []], $empty->data());

        $made = $this->internal('/internal/v1/web-sessions/app-passwords/create', ['token' => $token, 'current_password' => self::MAILBOX_PW, 'name' => 'Laptop']);
        self::assertSame(201, $made->status, $made->body);
        $this->assertMatches('internalWebAppPasswordCreate', 201, $made->body);
        $password = (string) $made->data()['password'];
        self::assertSame(200, $this->internal('/internal/v1/auth', ['username' => 'one@mail.example.com', 'password' => $password, 'protocol' => 'imap'])->status);
        $listed = $list();
        $this->assertMatches('internalWebAppPasswords', 200, $listed->body);
        self::assertSame(['Laptop'], array_column($listed->data()['app_passwords'], 'name'));
        self::assertStringNotContainsString($password, $listed->body);
        self::assertSame('one@mail.example.com', $this->db->value('SELECT created_by_label FROM mailbox_app_passwords'));

        // the current password is asked again (#1778): without it, with a wrong one or with an app password, nothing is made
        foreach ([
            'none' => [[], 'required'],
            'wrong' => [['current_password' => 'mailkern-not-the-password'], 'wrong'],
            'an app password' => [['current_password' => $password], 'wrong'],
        ] as $case => [$given, $code]) {
            $refused = $this->internal('/internal/v1/web-sessions/app-passwords/create', ['token' => $token, 'name' => 'Stolen'] + $given);
            self::assertSame(422, $refused->status, "$case: $refused->body");
            $this->assertMatches('internalWebAppPasswordCreate', 422, $refused->body);
            self::assertSame(['/current_password', $code], [$refused->data()['errors'][0]['pointer'], $refused->data()['errors'][0]['code']], $case);
            foreach ($given as $secret) {
                self::assertStringNotContainsString($secret, $refused->body, $case);
            }
        }
        self::assertSame(['Laptop'], array_column($list()->data()['app_passwords'], 'name'));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.app_password_created'"));
        $audit = (string) json_encode($this->db->rows('SELECT * FROM audit_events'), JSON_THROW_ON_ERROR | JSON_INVALID_UTF8_SUBSTITUTE);
        foreach ([self::MAILBOX_PW, 'mailkern-not-the-password', $password] as $secret) {
            self::assertStringNotContainsString($secret, $audit);
        }

        // another mailbox's app password is not found from here
        $two = $this->services->mailDirectory()->addMailbox($tenant, 'two@mail.example.com', self::MAILBOX_PW, Actor::system(), 5_000_000, null, ['imap', 'jmap']);
        $theirs = $this->services->mailboxAppPasswordService()->create($this->operatorActor(), $tenant->publicId, $two->publicId, ['name' => 'Theirs']);
        $notMine = $this->internal('/internal/v1/web-sessions/app-passwords/revoke', ['token' => $token, 'id' => $theirs['app_password']->publicId]);
        self::assertSame(404, $notMine->status);
        $this->assertMatches('internalWebAppPasswordRevoke', 404, $notMine->body);

        $revoked = $this->internal('/internal/v1/web-sessions/app-passwords/revoke', ['token' => $token, 'id' => $made->data()['app_password']['id']]);
        self::assertSame(204, $revoked->status);
        self::assertSame(401, $this->internal('/internal/v1/auth', ['username' => 'one@mail.example.com', 'password' => $password, 'protocol' => 'imap'])->status);
        self::assertSame(['app_passwords' => []], $list()->data());
        self::assertSame(2, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action IN ('mailbox.app_password_created', 'mailbox.app_password_revoked') AND actor_type = 'mailbox'"));

        // the limit holds, and a bad name is refused
        for ($i = 0; $i < 10; $i++) {
            self::assertSame(201, $this->internal('/internal/v1/web-sessions/app-passwords/create', ['token' => $token, 'current_password' => self::MAILBOX_PW, 'name' => "Device $i"])->status);
        }
        $full = $this->internal('/internal/v1/web-sessions/app-passwords/create', ['token' => $token, 'current_password' => self::MAILBOX_PW, 'name' => 'One more']);
        self::assertSame([409, 'limit_reached'], [$full->status, $full->data()['code']]);
        self::assertSame(422, $this->internal('/internal/v1/web-sessions/app-passwords/create', ['token' => $token, 'current_password' => self::MAILBOX_PW, 'name' => ''])->status);

        // without a live session nothing is listed, made or revoked
        $this->internal('/internal/v1/web-sessions/sign-out', ['token' => $token]);
        self::assertSame(401, $list()->status);
        self::assertSame(401, $this->internal('/internal/v1/web-sessions/app-passwords/create', ['token' => $token, 'current_password' => self::MAILBOX_PW, 'name' => 'Late'])->status);
    }

    public function testBadBodiesAreRefusedWithoutEchoingThem(): void
    {
        $this->setUpMailbox();
        $secret = 'mailkern-secret-' . str_repeat('s', 200);
        foreach ([
            ['/internal/v1/web-sessions', ['username' => 'one@mail.example.com', 'password' => $secret . str_repeat('s', 1000)], 422],
            ['/internal/v1/web-sessions', ['username' => 'one@mail.example.com', 'password' => 'mailkern-secret-x', 'extra' => 'mailkern-secret-x'], 422],
            ['/internal/v1/web-sessions/check', ['token' => $secret], 422],
            ['/internal/v1/web-sessions/check', ['token' => ['mailkern-secret-x']], 422],
            ['/internal/v1/web-sessions/password', ['token' => 'mailkern-secret-x', 'current_password' => 'mailkern-secret-y'], 422],
            ['/internal/v1/web-sessions/check', '{"token": "mailkern-secret-x"', 400],
            ['/internal/v1/web-sessions/sign-out', str_repeat(' ', InternalApi::MAX_BODY + 1), 413],
        ] as $i => [$path, $body, $status]) {
            $r = $this->internal($path, $body);
            self::assertSame($status, $r->status, "case $i: $r->body");
            self::assertStringNotContainsString('mailkern-secret', $r->body, "case $i");
        }
        self::assertSame(415, $this->internal('/internal/v1/web-sessions/check', 'token=x', ['Content-Type' => 'application/x-www-form-urlencoded'])->status);
        $noToken = $this->services->httpKernel()->handle(new Request('POST', '/internal/v1/web-sessions/check', 'int-x', ['content-type' => 'application/json'], [], '{"token":"x"}', [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
        self::assertSame(401, $noToken->status, 'the service token is needed here too');
    }
}
