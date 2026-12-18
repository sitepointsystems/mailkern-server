<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\ConfigException;
use Mailkern\Kernel\Logger;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\Linked\GoogleOAuth;
use Mailkern\MailServer\Linked\GoogleOAuthCallback;
use Mailkern\MailServer\Linked\LinkedAccountCalendar;
use Mailkern\MailServer\Linked\LinkedAccountJmap;
use Mailkern\MailServer\Linked\LinkedAccountOAuth;
use Mailkern\MailServer\Mailbox;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeGoogleOAuthServer;
use Mailkern\Tests\Fakes\FakeLinkedAccountCheck;
use Mailkern\Tests\Support\AppTestCase;
use Symfony\Component\Yaml\Yaml;

/**
 * Google sign-in for a linked Gmail account, with the person's own OAuth client (#1036, slice L6). It runs against a
 * fake of Google's OAuth server (tests/Fakes/FakeGoogleOAuthServer.php) and the fake connection test, through the
 * internal API as mk-mail hands on the JMAP calls, and through Google's redirect back to /oauth/google/callback. The
 * client secret, the code, the state and every token are made per test, and none is in an answer, a page, the log,
 * the audit or a column in the clear.
 */
final class LinkedAccountOAuthTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string BASE = 'https://mailkern.example.com';
    private const string ADDRESS = 'person@gmail.example';
    private const string CLIENT_ID = '123456789012-abcdefghijklmnopqrstuvwxyz012345.apps.googleusercontent.com';

    private OpenApi $spec;
    private FakeLinkedAccountCheck $check;
    private FakeGoogleOAuthServer $google;
    private string $secret;
    /** @var bool whether the fake servers take the access tokens Google handed out */
    private bool $serversTakeTokens = true;
    /** @var resource */
    private $log;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN, 'PUBLIC_URL' => self::BASE]), $this->clock);
        $this->secret = 'GOCSPX-' . bin2hex(random_bytes(12));
        $this->google = new FakeGoogleOAuthServer();
        $this->google->addClient(self::CLIENT_ID, $this->secret, self::BASE . GoogleOAuth::CALLBACK_PATH);
        $this->services->useGoogleOAuthHttp($this->google);
        $this->check = new FakeLinkedAccountCheck();
        $this->check->takesToken = fn (string $token): bool => $this->serversTakeTokens && in_array($token, $this->google->accessTokens, true);
        $this->services->useLinkedAccountCheck($this->check);
        $log = fopen('php://memory', 'w+b');
        self::assertIsResource($log);
        $this->log = $log;
        $this->services->useLogger(new Logger('debug', $this->log));
        $this->spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
    }

    /** @param array<string, string> $headers */
    private function internal(string $method, string $path, mixed $body = null): Response
    {
        $raw = $body === null ? '' : json_encode($body, JSON_THROW_ON_ERROR);
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), ['authorization' => 'Bearer ' . self::TOKEN, 'content-type' => 'application/json'], [], $raw, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }

    /**
     * One JMAP call as mk-mail hands it on; the answer's response or error.
     *
     * @param array<string, mixed> $args
     * @return array<string, mixed>
     */
    private function jmap(Mailbox $mailbox, string $method, array $args): array
    {
        $r = $this->internal('POST', '/internal/v1/linked-accounts/jmap', [
            'mailbox' => ['address' => $mailbox->address, 'store' => ['tenant' => $mailbox->tenantStoreId, 'mailbox' => $mailbox->storeId]],
            'method' => $method,
            'arguments' => (object) ($args + ['accountId' => 'm1']),
        ]);
        self::assertSame(200, $r->status, $r->body);
        $this->assertMatches('internalLinkedAccountsCall', 200, $r->body);
        $this->assertNoSecret($r->body);
        return $r->data();
    }

    /** Google's redirect back, as the person's browser follows it. @param array<string, string> $query */
    private function comeBack(array $query, string $ip = '10.0.0.3'): Response
    {
        $r = $this->services->httpKernel()->handle(new Request('GET', GoogleOAuth::CALLBACK_PATH, 'req-' . bin2hex(random_bytes(4)), [], $query, '', [], [], $ip));
        foreach ($query as $value) {
            self::assertStringNotContainsString($value, $r->body, 'The page quotes the redirect');
        }
        $this->assertNoSecret($r->body);
        self::assertSame('no-store', $r->headers['Cache-Control'] ?? null);
        self::assertSame('no-referrer', $r->headers['Referrer-Policy'] ?? null);
        self::assertStringContainsString("default-src 'none'", $r->headers['Content-Security-Policy'] ?? '');
        return $r;
    }

    /** @param array<string, mixed> $extra @return array<string, mixed> LinkedAccount/signIn's answer */
    private function startSignIn(Mailbox $mailbox, array $extra = []): array
    {
        $got = $this->jmap($mailbox, 'LinkedAccount/signIn', $extra + ['account' => ['address' => 'Person@Gmail.example', 'displayName' => 'A Person'], 'clientId' => self::CLIENT_ID, 'clientSecret' => $this->secret]);
        self::assertArrayHasKey('response', $got, json_encode($got, JSON_THROW_ON_ERROR));
        return $got['response'];
    }

    /** Start a sign-in, consent at Google and come back; the callback's page. @param array<string, mixed> $extra */
    private function linkWithGoogle(Mailbox $mailbox, array $extra = [], bool $allow = true, bool $grantMail = true): array
    {
        $started = $this->startSignIn($mailbox, $extra);
        $page = $this->comeBack($this->google->consent($started['url'], $allow, $grantMail));
        return ['started' => $started, 'page' => $page, 'status' => $this->signInState($mailbox, $started['signInId'])];
    }

    /** @return array<string, mixed> */
    private function signInState(Mailbox $mailbox, string $signInId): array
    {
        return $this->jmap($mailbox, 'LinkedAccount/signInStatus', ['signInId' => $signInId])['response'];
    }

    /** @return list<array<string, mixed>> */
    private function accounts(Mailbox $mailbox): array
    {
        return $this->jmap($mailbox, 'LinkedAccount/get', ['ids' => null])['response']['list'];
    }

    private function assertMatches(string $operationId, int $status, string $body): void
    {
        $op = $this->spec->operation($operationId);
        $errors = (new SchemaValidator())->errors(json_decode($body, false, 512, JSON_THROW_ON_ERROR), $op->responses[(string) $status] ?? []);
        self::assertSame([], $errors, "$operationId $status: " . json_encode($errors) . " $body");
    }

    /** No client secret and no token Google handed out. */
    private function assertNoSecret(string $text): void
    {
        self::assertStringNotContainsString($this->secret, $text);
        foreach ([...$this->google->accessTokens, ...array_keys($this->google->refreshTokens)] as $token) {
            self::assertStringNotContainsString($token, $text);
        }
    }

    /** The log, the audit and every column hold none of them in the clear. */
    private function assertNoSecretKept(): void
    {
        rewind($this->log);
        $this->assertNoSecret((string) stream_get_contents($this->log));
        $this->assertNoSecret(json_encode($this->db->rows('SELECT * FROM audit_events'), JSON_THROW_ON_ERROR));
        $this->assertNoSecret(json_encode($this->db->rows('SELECT * FROM linked_accounts'), JSON_THROW_ON_ERROR));
        $this->assertNoSecret(json_encode($this->db->rows('SELECT * FROM linked_account_sign_ins'), JSON_THROW_ON_ERROR));
    }

    /** @return array{tenant: Tenant, mailbox: Mailbox} */
    private function setUpMailbox(): array
    {
        $tenant = $this->tenant('Mail Co');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'mail.example.com', Actor::system());
        $mailbox = $directory->addMailbox($tenant, 'one@mail.example.com', 'mailkern-mailbox-password', Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
        return ['tenant' => $tenant, 'mailbox' => $mailbox];
    }

    /** @return list<string> */
    private function auditActions(): array
    {
        return array_map('strval', $this->db->column("SELECT action FROM audit_events WHERE action LIKE 'mailbox.linked_account%' ORDER BY id"));
    }

    /**
     * What a container with these two settings and none of Coolify's offers: the sign-in methods, the redirect address
     * and the address SES feedback is subscribed at.
     *
     * @return array{0: list<string>, 1: ?string, 2: ?string}
     */
    private function offered(string $oauthBase, string $publicUrl): array
    {
        $this->services = new Services($this->configWith([
            'MAILSERVER_SERVICE_TOKEN' => self::TOKEN, 'MAILSERVER_OAUTH_BASE_URL' => $oauthBase, 'PUBLIC_URL' => $publicUrl,
            'SERVICE_URL_WEB' => '', 'SERVICE_FQDN_WEB_8080' => '', 'SERVICE_FQDN_WEB' => '',
        ]), $this->clock);
        $this->services->useLinkedAccountCheck($this->check);
        $r = $this->internal('GET', '/internal/v1/linked-accounts/capability');
        self::assertSame(200, $r->status, $r->body);
        $cap = $r->data();
        return [$cap['authMethods'], $cap['oauth']['google']['redirectUri'] ?? null, $this->services->feedbackBaseUrl()];
    }

    public function testTheSignInsOwnAddressOffersItWithoutPublicUrl(): void
    {
        $both = ['password', 'oauth'];
        $own = 'https://test.example.com';
        self::assertSame([$both, $own . '/oauth/google/callback', null], $this->offered($own, ''), 'its own address alone; SES feedback still has none');
        self::assertSame([$both, $own . ':8443/oauth/google/callback', null], $this->offered($own . ':8443', ''), 'with a port');
        self::assertSame([['password'], null, null], $this->offered('', ''), 'neither');
        self::assertSame([$both, self::BASE . '/oauth/google/callback', self::BASE], $this->offered('', self::BASE), 'PUBLIC_URL alone, as before');
        self::assertSame([$both, $own . '/oauth/google/callback', self::BASE], $this->offered($own, self::BASE), 'both: its own for the sign-in, PUBLIC_URL for the rest');
    }

    public function testABadSignInAddressStopsTheStart(): void
    {
        $bad = ['http://test.example.com', 'test.example.com', 'https://', 'https://test.example.com/', 'https://test.example.com/app',
            'https://test.example.com?a=b', 'https://test.example.com#a', 'https://person@test.example.com', 'https://test.example.com:99999'];
        foreach ($bad as $value) {
            $said = null;
            try {
                new Services($this->configWith(['MAILSERVER_OAUTH_BASE_URL' => $value, 'PUBLIC_URL' => self::BASE]), $this->clock);
            } catch (ConfigException $e) {
                $said = $e->getMessage();
            }
            self::assertStringContainsString('MAILSERVER_OAUTH_BASE_URL', (string) $said, "$value was taken");
        }
    }

    public function testTheComposeFilePassesTheSignInsAddressEmptyByDefault(): void
    {
        $file = dirname(__DIR__, 2) . '/docker-compose.yml';
        self::assertSame(1, substr_count((string) file_get_contents($file), 'MAILSERVER_OAUTH_BASE_URL: ${MAILSERVER_OAUTH_BASE_URL:-}'));
        $compose = Yaml::parseFile($file, Yaml::PARSE_CUSTOM_TAGS);
        foreach (['web', 'worker', 'scheduler'] as $service) {
            self::assertArrayHasKey('MAILSERVER_OAUTH_BASE_URL', (array) ($compose['services'][$service]['environment'] ?? []), $service);
        }
    }

    public function testTheCapabilityOffersGoogleWhereMailkernHasAnHttpsAddress(): void
    {
        $r = $this->internal('GET', '/internal/v1/linked-accounts/capability');
        self::assertSame(200, $r->status, $r->body);
        $this->assertMatches('internalLinkedAccountsCapability', 200, $r->body);
        $cap = $r->data();
        self::assertSame(['password', 'oauth'], $cap['authMethods']);
        $google = $cap['oauth']['google'];
        self::assertSame(['gmail', self::BASE . '/oauth/google/callback', 'https://mail.google.com/', 10], [$google['preset'], $google['redirectUri'], $google['scope'], $google['signInMinutes']]);
        self::assertStringContainsString($google['redirectUri'], implode("\n", $google['guide']['steps']), 'The guide names the address to register');
        self::assertStringContainsString('Personal mode', implode("\n", $google['guide']['steps']));
        self::assertStringContainsString('Internal', implode("\n", $google['guide']['workspace']));
        self::assertStringContainsString('7 days', implode("\n", $google['guide']['notes']));
        // #1418: the scopes the calendar adds, and what the person does for it in their project
        self::assertSame(GoogleOAuth::CALENDAR_SCOPES, $google['calendarScopes']);
        self::assertStringContainsString('Google Calendar API', implode("\n", $google['guide']['calendar']));

        // without an HTTPS address of its own, no Google sign-in is offered, and signIn says so
        $this->services->useFeedbackBaseUrl(null);
        self::assertSame(['password'], $this->internal('GET', '/internal/v1/linked-accounts/capability')->data()['authMethods']);
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $got = $this->jmap($mailbox, 'LinkedAccount/signIn', ['account' => ['address' => self::ADDRESS], 'clientId' => self::CLIENT_ID, 'clientSecret' => $this->secret]);
        self::assertSame('serverUnavailable', $got['error']['type']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM linked_account_sign_ins'));
    }

    public function testASignInWithGoogleLinksTheAccount(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $started = $this->startSignIn($mailbox);
        self::assertSame(['accountId', 'signInId', 'url', 'expiresAt'], array_keys($started));
        self::assertMatchesRegularExpression('/^lsi_[0-9A-Z]{26}$/', $started['signInId']);
        self::assertSame('2026-12-03T12:10:00Z', $started['expiresAt']);
        parse_str((string) parse_url($started['url'], PHP_URL_QUERY), $q);
        self::assertStringStartsWith(GoogleOAuth::AUTH_URL . '?', $started['url']);
        self::assertSame([self::CLIENT_ID, self::BASE . '/oauth/google/callback', 'code', 'https://mail.google.com/', 'offline', 'consent', 'S256', self::ADDRESS], [
            $q['client_id'], $q['redirect_uri'], $q['response_type'], $q['scope'], $q['access_type'], $q['prompt'], $q['code_challenge_method'], $q['login_hint'],
        ]);
        self::assertMatchesRegularExpression('/^[A-Za-z0-9_-]{43}$/', $q['state']);
        self::assertMatchesRegularExpression('/^[A-Za-z0-9_-]{43}$/', $q['code_challenge']);
        self::assertSame('pending', $this->signInState($mailbox, $started['signInId'])['state']);
        self::assertSame([], $this->accounts($mailbox));

        $back = $this->google->consent($started['url']);
        $page = $this->comeBack($back);
        self::assertSame(200, $page->status);
        self::assertStringContainsString('The account is linked', $page->body);
        self::assertStringContainsString(self::ADDRESS, $page->body);

        $status = $this->signInState($mailbox, $started['signInId']);
        self::assertSame(['linked', null, null], [$status['state'], $status['reason'], $status['description']]);
        [$account] = $this->accounts($mailbox);
        self::assertSame($status['linkedAccountId'], $account['id']);
        self::assertSame(LinkedAccountJmap::PROPERTIES, array_keys($account));
        self::assertSame([self::ADDRESS, 'A Person', 'gmail', self::ADDRESS, 'oauth', self::CLIENT_ID, true, 12, 'active', null, true], [
            $account['address'], $account['displayName'], $account['preset'], $account['username'], $account['auth'], $account['oauthClientId'],
            $account['credentialsHeld'], $account['historyMonths'], $account['state'], $account['stateReason'], $account['lastCheck']['ok'],
        ]);
        self::assertSame(['host' => 'imap.gmail.com', 'port' => 993], $account['imap']);
        // both logins were XOAUTH2 with the access token, for the address
        self::assertSame(['imap imap.gmail.com:993/' . self::ADDRESS . ' smtp smtp.gmail.com:465/tls/' . self::ADDRESS . ' xoauth2'], $this->check->asked);
        // the code went to Google with the secret, the same redirect address and the PKCE verifier
        [$exchange] = $this->google->posted;
        self::assertSame(['authorization_code', $back['code'], self::CLIENT_ID, $this->secret, self::BASE . '/oauth/google/callback'], [$exchange['grant_type'], $exchange['code'], $exchange['client_id'], $exchange['client_secret'], $exchange['redirect_uri']]);
        self::assertSame(['mailbox.linked_account_created'], $this->auditActions());
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mailbox.linked_account_created'"), true);
        self::assertSame(['oauth', self::CLIENT_ID], [$detail['auth'], $detail['oauth_client']]);
        self::assertSame('mailbox', $this->db->value("SELECT actor_type FROM audit_events WHERE action = 'mailbox.linked_account_created'"));
        // the console sees it too, with the client's id and never its secret
        $console = $this->db->row('SELECT oauth_client_id, oauth_secret_sealed, password_sealed, oauth_access_sealed FROM linked_accounts');
        self::assertSame(self::CLIENT_ID, $console['oauth_client_id']);
        self::assertNotNull($console['oauth_secret_sealed']);
        self::assertNotNull($console['oauth_access_sealed']);
        // the sign-in's sealed verifier and secret are blanked once it has ended
        self::assertSame(['', ''], array_values($this->db->row('SELECT verifier_sealed, secret_sealed FROM linked_account_sign_ins')));

        // the same redirect again is not taken a second time
        $again = $this->comeBack($back);
        self::assertSame(400, $again->status);
        self::assertStringContainsString('not known, or was used already', $again->body);
        self::assertCount(1, $this->accounts($mailbox));
        self::assertCount(1, $this->google->posted);
        $this->assertNoSecretKept();
    }

    public function testTheCallbackIsLimitedPerClientAddressAndAValidStateStillCompletesWithinIt(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $started = $this->startSignIn($mailbox);
        $back = $this->google->consent($started['url']);
        $guess = ['state' => 'a-guessed-state-' . bin2hex(random_bytes(6)), 'code' => '4/0guess'];
        // 29 guesses and the real redirect: 30 calls in the minute, all answered
        for ($i = 1; $i < GoogleOAuthCallback::LIMIT; $i++) {
            self::assertSame(400, $this->comeBack($guess)->status, "call $i");
        }
        $page = $this->comeBack($back);
        self::assertSame(200, $page->status);
        self::assertStringContainsString('The account is linked', $page->body);
        self::assertCount(1, $this->accounts($mailbox));

        // the 31st call in the minute is limited, with the same headers, and nothing is looked up
        $limited = $this->comeBack($guess);
        self::assertSame(429, $limited->status);
        self::assertStringContainsString('Too many tries', $limited->body);
        self::assertMatchesRegularExpression('/^[1-9]\d*$/', $limited->headers['Retry-After'] ?? '');
        self::assertLessThanOrEqual(60, (int) $limited->headers['Retry-After']);
        self::assertSame(429, $this->comeBack($back)->status);
        // another address has its own budget, and the next minute starts again
        self::assertSame(400, $this->comeBack($guess, '10.0.0.4')->status);
        $this->clock->advance('PT1M');
        self::assertSame(400, $this->comeBack($guess)->status);
        self::assertCount(1, $this->google->posted);
    }

    public function testTheCallbacksCleanUpRunsAtMostOnceAMinute(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $outcomes = fn (): array => array_map(fn (array $r): string => $r['outcome'] . '/' . ($r['outcome_reason'] ?? ''), $this->db->rows('SELECT outcome, outcome_reason FROM linked_account_sign_ins ORDER BY id'));
        $guess = ['state' => 'a-guessed-state', 'code' => '4/0guess'];
        // two sign-ins at 12:00:00 (they run out at 12:10:00), one at 12:00:30 (12:10:30)
        $this->startSignIn($mailbox);
        $this->startSignIn($mailbox);
        $this->clock->advance('PT30S');
        $this->startSignIn($mailbox);
        // 12:10:10, the first call of the minute: the two past their time end as expired
        $this->clock->advance('PT9M40S');
        $this->comeBack($guess);
        self::assertSame(['failed/expired', 'failed/expired', 'pending/'], $outcomes());
        // 12:10:40: the third has run out, and the clean-up waits for the next minute
        $this->clock->advance('PT30S');
        $this->comeBack($guess);
        self::assertSame(['failed/expired', 'failed/expired', 'pending/'], $outcomes());
        // 12:11:00
        $this->clock->advance('PT20S');
        $this->comeBack($guess);
        self::assertSame(['failed/expired', 'failed/expired', 'failed/expired'], $outcomes());
        // a state past its time is never taken, even before the clean-up has seen it: started 12:11:30, out at 12:21:30,
        // the clean-up ran at 12:21:10 and Google's redirect comes back at 12:21:40
        $this->clock->advance('PT30S');
        $fourth = $this->startSignIn($mailbox);
        $back = $this->google->consent($fourth['url']);
        $this->clock->advance('PT9M40S');
        $this->comeBack($guess);
        self::assertSame('pending/', $outcomes()[3]);
        $this->clock->advance('PT30S');
        $late = $this->comeBack($back);
        self::assertSame(400, $late->status);
        self::assertSame(['failed', 'expired'], [$this->signInState($mailbox, $fourth['signInId'])['state'], $this->signInState($mailbox, $fourth['signInId'])['reason']]);
        self::assertSame([], $this->google->posted);
        // ended sign-ins go an hour on, by the next minute's clean-up
        $this->clock->advance('PT2H');
        $this->comeBack($guess);
        self::assertSame([], $outcomes());
        self::assertSame([], $this->accounts($mailbox));
    }

    public function testTheAccessTokenIsRefreshedAndARevokedSignInAsksToSignInAgain(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $id = $this->linkWithGoogle($mailbox)['status']['linkedAccountId'];
        $posted = count($this->google->posted);

        // within its hour the kept access token is used: Google is not asked
        $check = $this->jmap($mailbox, 'LinkedAccount/check', ['id' => $id])['response']['check'];
        self::assertTrue($check['ok']);
        self::assertCount($posted, $this->google->posted);

        // after it, a new one comes with the refresh token
        $this->clock->advance('PT1H');
        self::assertTrue($this->jmap($mailbox, 'LinkedAccount/check', ['id' => $id])['response']['check']['ok']);
        self::assertCount($posted + 1, $this->google->posted);
        self::assertSame(['refresh_token', self::CLIENT_ID], [end($this->google->posted)['grant_type'], end($this->google->posted)['client_id']]);
        self::assertSame(end($this->google->accessTokens), $this->tokenLastUsed());

        // Google busy: nothing changes, try again later
        $this->clock->advance('PT1H');
        $this->google->busy = true;
        self::assertSame('serverUnavailable', $this->jmap($mailbox, 'LinkedAccount/check', ['id' => $id])['error']['type']);
        $this->google->busy = false;
        $this->google->down = true;
        self::assertSame('serverUnavailable', $this->jmap($mailbox, 'LinkedAccount/check', ['id' => $id])['error']['type']);
        $this->google->down = false;
        self::assertSame(['active', null, true], $this->stateOf($mailbox));

        // the person removes the access at Google: the account waits for them to sign in again, it never just stops
        $this->google->revoke(self::CLIENT_ID);
        $got = $this->jmap($mailbox, 'LinkedAccount/check', ['id' => $id]);
        self::assertSame('signInAgain', $got['error']['type']);
        self::assertSame(['paused', 'sign_in_again', false], $this->stateOf($mailbox));
        self::assertNull($this->db->value('SELECT password_sealed FROM linked_accounts'));
        self::assertNull($this->db->value('SELECT oauth_access_sealed FROM linked_accounts'));
        self::assertNotNull($this->db->value('SELECT oauth_secret_sealed FROM linked_accounts'), 'The client stays for the next sign-in');
        self::assertContains('mailbox.linked_account_sign_in_needed', $this->auditActions());
        $needed = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mailbox.linked_account_sign_in_needed'"), true);
        self::assertSame(['grant_refused', 'active'], [$needed['reason'], $needed['was']]);
        self::assertSame('system', $this->db->value("SELECT actor_type FROM audit_events WHERE action = 'mailbox.linked_account_sign_in_needed'"));
        // asking again does not reach Google, and resuming is refused
        $posted = count($this->google->posted);
        self::assertSame('signInAgain', $this->jmap($mailbox, 'LinkedAccount/check', ['id' => $id])['error']['type']);
        self::assertCount($posted, $this->google->posted);
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['state' => 'active']]])['response'];
        self::assertSame('signInAgain', $set['notUpdated'][$id]['type']);

        // signing in again, with the client the account keeps, makes it active
        $again = $this->linkWithGoogle($mailbox, ['id' => $id, 'account' => null, 'clientId' => null, 'clientSecret' => null]);
        self::assertSame(['linked', $id], [$again['status']['state'], $again['status']['linkedAccountId']]);
        self::assertSame(['active', null, true], $this->stateOf($mailbox));
        self::assertSame('mailbox.linked_account_signed_in', $this->auditActions()[array_key_last($this->auditActions())]);
        self::assertTrue($this->jmap($mailbox, 'LinkedAccount/check', ['id' => $id])['response']['check']['ok']);
        $this->assertNoSecretKept();
    }

    public function testThePullGetsAnAccessTokenAndARevokedSignInAsksToSignInAgain(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $id = $this->linkWithGoogle($mailbox)['status']['linkedAccountId'];
        $list = $this->internal('GET', '/internal/v1/linked-accounts/pull');
        $this->assertMatches('internalLinkedAccountsPull', 200, $list->body);
        $this->assertNoSecret($list->body);
        self::assertSame(['oauth', 'active'], [$list->data()['linked_accounts'][0]['auth'], $list->data()['linked_accounts'][0]['state']]);
        $version = $list->data()['linked_accounts'][0]['version'];
        $secret = fn (): Response => $this->internal('POST', "/internal/v1/linked-accounts/$id/secret", new \stdClass());
        $pause = fn (string $reason): Response => $this->internal('POST', "/internal/v1/linked-accounts/$id/pause", ['reason' => $reason]);

        // the access token only: never the refresh token or the client secret
        $r = $secret();
        self::assertSame([200, ['access_token' => end($this->google->accessTokens)]], [$r->status, $r->data()]);
        self::assertSame('no-store', $r->headers['Cache-Control'] ?? null);
        $this->assertMatches('internalLinkedAccountSecret', 200, $r->body);
        // after its hour a new one, and the account's version stays, so the pull's worker is not started again for it
        $this->clock->advance('PT1H');
        $old = end($this->google->accessTokens);
        $new = $secret()->data();
        self::assertSame(['access_token' => end($this->google->accessTokens)], $new);
        self::assertNotSame($old, end($this->google->accessTokens));
        self::assertSame($version, $this->internal('GET', '/internal/v1/linked-accounts/pull')->data()['linked_accounts'][0]['version']);
        // Google out of reach: the pull tries again later, and the account stays active
        $this->clock->advance('PT1H');
        $this->google->down = true;
        self::assertSame([503, 'google_unavailable'], [$secret()->status, $secret()->data()['code']]);
        $this->google->down = false;
        self::assertSame(['active', null, true], $this->stateOf($mailbox));

        // Gmail refuses the login though Google still takes the sign-in: paused with that reason, a new token kept
        $old = $secret()->data()['access_token'];
        self::assertSame(['state' => 'paused', 'state_reason' => 'sign_in_refused'], $pause('sign_in_refused')->data());
        self::assertSame(404, $secret()->status);
        self::assertNull($this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['state' => 'active']]])['response']['notUpdated']);
        self::assertNotSame($old, $secret()->data()['access_token']);

        // revoked within the token's hour: Gmail refuses the kept token, and the account asks to sign in again
        $this->google->revoke(self::CLIENT_ID);
        $r = $pause('sign_in_refused');
        $this->assertMatches('internalLinkedAccountPause', 200, $r->body);
        self::assertSame(['state' => 'paused', 'state_reason' => 'sign_in_again'], $r->data());
        self::assertSame(['paused', 'sign_in_again', false], $this->stateOf($mailbox));
        self::assertSame([404, 'no_secret'], [$secret()->status, $secret()->data()['code']]);

        // signed in again, then revoked after the hour: the pull's next question finds out, and is told there is nothing
        $this->linkWithGoogle($mailbox, ['id' => $id, 'account' => null, 'clientId' => null, 'clientSecret' => null]);
        self::assertSame(200, $secret()->status);
        $this->google->revoke(self::CLIENT_ID);
        $this->clock->advance('PT1H');
        self::assertSame([404, 'no_secret'], [$secret()->status, $secret()->data()['code']]);
        self::assertSame(['paused', 'sign_in_again', false], $this->stateOf($mailbox));
        $this->assertNoSecretKept();
    }

    public function testARefreshThatFailsDoesNotUndoASignInThatCameMeanwhile(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $id = $this->linkWithGoogle($mailbox)['status']['linkedAccountId'];
        $before = $this->services->linkedAccountService()->listAsOwner($this->ownerOf())[0];
        $this->linkWithGoogle($mailbox, ['id' => $id, 'account' => null, 'clientId' => null, 'clientSecret' => null]);
        // a caller that read the account before the new sign-in is refused by Google: the new sign-in stands
        $this->google->revoke(self::CLIENT_ID);
        $this->services->linkedAccountTokens()->refused($before);
        self::assertSame(['active', null, true], $this->stateOf($mailbox));
    }

    public function testSignInsThatDoNotWorkKeepNothingAndSayWhy(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $cases = [
            'declined' => fn (): array => $this->linkWithGoogle($mailbox, [], false),
            'scope_not_granted' => fn (): array => $this->linkWithGoogle($mailbox, [], true, false),
            'client_refused' => function () use ($mailbox): array {
                // a secret Google does not take: the consent works, the exchange does not
                $right = $this->secret;
                $this->google->clients[self::CLIENT_ID]['secret'] = 'GOCSPX-' . bin2hex(random_bytes(12));
                try {
                    return $this->linkWithGoogle($mailbox);
                } finally {
                    $this->google->clients[self::CLIENT_ID]['secret'] = $right;
                }
            },
            'no_refresh_token' => function () use ($mailbox): array {
                $this->google->giveRefreshToken = false;
                try {
                    return $this->linkWithGoogle($mailbox);
                } finally {
                    $this->google->giveRefreshToken = true;
                }
            },
            'sign_in_refused' => function () use ($mailbox): array {
                $this->serversTakeTokens = false;
                try {
                    return $this->linkWithGoogle($mailbox);
                } finally {
                    $this->serversTakeTokens = true;
                }
            },
            'google_unavailable' => function () use ($mailbox): array {
                $started = $this->startSignIn($mailbox);
                $back = $this->google->consent($started['url']);
                $this->google->down = true;
                try {
                    return ['page' => $this->comeBack($back), 'status' => $this->signInState($mailbox, $started['signInId'])];
                } finally {
                    $this->google->down = false;
                }
            },
        ];
        foreach ($cases as $reason => $run) {
            $this->clock->advance('PT1S');
            $got = $run();
            self::assertSame(['failed', $reason, null], [$got['status']['state'], $got['status']['reason'], $got['status']['linkedAccountId']], $reason);
            self::assertSame(LinkedAccountOAuth::REASONS[$reason], $got['status']['description']);
            self::assertStringContainsString('The account was not linked', $got['page']->body, $reason);
            self::assertStringContainsString(htmlspecialchars(LinkedAccountOAuth::REASONS[$reason], ENT_QUOTES | ENT_HTML5), $got['page']->body, $reason);
            self::assertSame([], $this->accounts($mailbox), $reason);
        }
        // every ended sign-in is blanked
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM linked_account_sign_ins WHERE verifier_sealed <> '' OR secret_sealed <> ''"));
        self::assertContains('mailbox.linked_account_sign_in_failed', $this->auditActions());
        self::assertNotContains('mailbox.linked_account_created', $this->auditActions());

        // a sign-in that took longer than 10 minutes, and a state that is not known
        $started = $this->startSignIn($mailbox);
        $back = $this->google->consent($started['url']);
        $this->clock->advance('PT11M');
        self::assertSame(400, $this->comeBack($back)->status);
        self::assertSame(['failed', 'expired'], [$this->signInState($mailbox, $started['signInId'])['state'], $this->signInState($mailbox, $started['signInId'])['reason']]);
        self::assertSame(400, $this->comeBack(['state' => 'not-a-known-state', 'code' => '4/0abc'])->status);
        self::assertSame(400, $this->comeBack([])->status);
        self::assertSame([], $this->accounts($mailbox));
        $this->assertNoSecretKept();
    }

    public function testASignInStartsOnlyWithWhatItNeeds(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $refused = function (array $args) use ($mailbox): array {
            $got = $this->jmap($mailbox, 'LinkedAccount/signIn', $args);
            self::assertArrayHasKey('error', $got, json_encode($got, JSON_THROW_ON_ERROR));
            return $got['error'];
        };
        $base = ['account' => ['address' => self::ADDRESS], 'clientId' => self::CLIENT_ID, 'clientSecret' => $this->secret];
        $e = $refused(['clientId' => 'not-a-client'] + $base);
        self::assertSame(['invalidArguments', ['clientId']], [$e['type'], $e['properties']]);
        $e = $refused(['clientSecret' => 'has spaces in it'] + $base);
        self::assertSame(['invalidArguments', ['clientSecret']], [$e['type'], $e['properties']]);
        $e = $refused(['account' => ['address' => 'not an address']] + $base);
        self::assertSame(['invalidArguments', ['account/address']], [$e['type'], $e['properties']]);
        $e = $refused(['account' => ['address' => self::ADDRESS, 'preset' => 'gmail', 'password' => 'x']] + $base);
        self::assertSame(['invalidArguments', ['account/preset', 'account/password']], [$e['type'], $e['properties']]);
        $e = $refused(['account' => ['address' => 'one@mail.example.com']] + $base);
        self::assertSame(['ownAddress', ['account/address']], [$e['type'], $e['properties']]);
        self::assertSame('invalidArguments', $refused(['id' => 'lnk_00000000000000000000000000', 'account' => null] + $base)['type']);
        self::assertSame('invalidArguments', $refused(['account' => null, 'id' => null] + $base)['type']);
        self::assertSame('invalidArguments', $refused(['unknown' => 1] + $base)['type']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM linked_account_sign_ins'));

        // an account that does not sign in with Google cannot be made by LinkedAccount/set as one
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['create' => ['x' => ['address' => self::ADDRESS, 'preset' => 'gmail', 'auth' => 'oauth']]])['response'];
        self::assertSame(['invalidProperties', ['auth']], [$set['notCreated']['x']['type'], $set['notCreated']['x']['properties']]);

        // at most five sign-ins of a mailbox are open at once
        for ($i = 0; $i < LinkedAccountOAuth::MAX_OPEN_PER_MAILBOX; $i++) {
            $this->startSignIn($mailbox);
        }
        $e = $refused($base);
        self::assertSame('rateLimit', $e['type']);
        self::assertSame(600, $e['retryAfter']);
        $this->clock->advance('PT11M');
        $this->startSignIn($mailbox);
        $this->assertNoSecretKept();
    }

    public function testAnOAuthAccountKeepsItsLoginAndLosesItsTokensWithTheMailbox(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $id = $this->linkWithGoogle($mailbox)['status']['linkedAccountId'];

        // its login and servers change only by signing in again; its name does change
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['password' => 'an-app-password']]])['response'];
        self::assertSame(['signsInWithGoogle', ['password']], [$set['notUpdated'][$id]['type'], $set['notUpdated'][$id]['properties']]);
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['imap' => ['host' => 'imap.example.net']]]])['response'];
        self::assertSame('signsInWithGoogle', $set['notUpdated'][$id]['type']);
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['displayName' => 'Another Name']]])['response'];
        self::assertNull($set['notUpdated']);
        self::assertSame('Another Name', $this->accounts($mailbox)[0]['displayName']);
        // pause and resume by the person work as for any account
        $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['state' => 'paused']]]);
        self::assertNull($this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['state' => 'active']]])['response']['notUpdated']);

        // a sign-in left open, then the mailbox is deleted: every token, the secret and the sign-in go
        $this->startSignIn($mailbox, ['id' => $id, 'account' => null]);
        $this->services->mailboxService()->delete($this->operatorActor(), $tenant->publicId, $mailbox->publicId);
        $row = $this->db->row('SELECT state, state_reason, password_sealed, oauth_secret_sealed, oauth_access_sealed, oauth_access_expires_at, oauth_client_id FROM linked_accounts');
        self::assertSame(['paused', 'mailbox_deleted', null, null, null, null, self::CLIENT_ID], array_values($row));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM linked_account_sign_ins'));
        $this->assertNoSecretKept();
    }

    /**
     * #1418 S1: a sign-in with the calendar asks Google for Gmail's scope and the calendar's two in one consent; one
     * without asks for Gmail's alone (as testASignInWithGoogleLinksTheAccount shows). The account keeps what was granted,
     * and its calendar is on and waits for the sync. It can be turned off and on again without a new sign-in, and a
     * sign-in again that does not say keeps it on.
     */
    public function testASignInWithTheCalendarAsksForItsScopesAndTurnsItOn(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $all = implode(' ', GoogleOAuth::scopes(true));
        $linked = $this->linkWithGoogle($mailbox, ['calendar' => true]);
        self::assertSame($all, $this->google->lastScopeAsked);
        self::assertSame('linked', $linked['status']['state']);
        self::assertStringNotContainsString('Google Calendar was not ticked', $linked['page']->body);
        $id = $linked['status']['linkedAccountId'];
        [$account] = $this->accounts($mailbox);
        self::assertSame(['enabled' => true, 'state' => 'pending', 'reason' => LinkedAccountCalendar::WORDS['pending'], 'calendars' => null, 'skipped' => null], $account['calendar']);
        self::assertSame([$all, 1, 'pending', null], array_values($this->db->row('SELECT oauth_scopes, calendar_enabled, calendar_state, calendar_state_reason FROM linked_accounts')));
        self::assertSame(['mailbox.linked_account_created', 'mailbox.linked_account_calendar_enabled'], $this->auditActions());
        $created = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mailbox.linked_account_created'"), true);
        self::assertSame(GoogleOAuth::scopes(true), $created['scopes']);
        $enabled = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mailbox.linked_account_calendar_enabled'"), true);
        self::assertSame(['sign_in', 'pending'], [$enabled['via'], $enabled['state']]);

        // off and on again by an update, as `calendar/enabled` or `calendar`: the scopes stay, so no sign-in is needed
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['calendar/enabled' => false]]])['response'];
        self::assertNull($set['notUpdated'], json_encode($set));
        self::assertSame(['enabled' => false, 'state' => 'off', 'reason' => null], array_slice($this->accounts($mailbox)[0]['calendar'], 0, 3));
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['calendar' => ['enabled' => true]]]])['response'];
        self::assertNull($set['notUpdated'], json_encode($set));
        self::assertSame('pending', $this->accounts($mailbox)[0]['calendar']['state']);
        $actions = $this->auditActions();
        self::assertSame(['mailbox.linked_account_calendar_disabled', 'mailbox.linked_account_calendar_enabled'], array_slice($actions, -2));
        self::assertNotContains('mailbox.linked_account_updated', $actions, 'the switch alone is no other change');
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['calendar' => true]]])['response'];
        self::assertSame(['invalidProperties', ['calendar']], [$set['notUpdated'][$id]['type'], $set['notUpdated'][$id]['properties']]);
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['create' => ['x' => ['address' => 'other@gmail.example', 'preset' => 'gmail', 'password' => 'x', 'calendar' => ['enabled' => true]]]])['response'];
        self::assertSame('invalidProperties', $set['notCreated']['x']['type'], 'a create is a password account: it has no calendar');

        // signing in again without saying keeps the calendar, and asks for its scopes again
        $this->linkWithGoogle($mailbox, ['id' => $id, 'account' => null, 'clientId' => null, 'clientSecret' => null]);
        self::assertSame($all, $this->google->lastScopeAsked);
        self::assertSame('pending', $this->accounts($mailbox)[0]['calendar']['state']);
        // and one that says false turns it off
        $this->linkWithGoogle($mailbox, ['id' => $id, 'account' => null, 'clientId' => null, 'clientSecret' => null, 'calendar' => false]);
        self::assertSame(GoogleOAuth::SCOPE, $this->google->lastScopeAsked);
        self::assertSame(['enabled' => false, 'state' => 'off'], array_slice($this->accounts($mailbox)[0]['calendar'], 0, 2));
        self::assertSame('mailbox.linked_account_calendar_disabled', $this->auditActions()[array_key_last($this->auditActions())]);
        self::assertSame('invalidArguments', $this->jmap($mailbox, 'LinkedAccount/signIn', ['id' => $id, 'calendar' => 'yes'])['error']['type']);
        $this->assertNoSecretKept();
    }

    /**
     * #1418 S1: a consent that leaves the calendar's scopes out links the mail all the same, and the calendar says
     * scope_missing with words the webmail can show. "Add calendar" (a sign-in again with the calendar) brings it, and
     * the audit records the scopes that sign-in added.
     */
    public function testAConsentWithoutTheCalendarLinksTheMailAndAddCalendarBringsIt(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $started = $this->startSignIn($mailbox, ['calendar' => true]);
        $page = $this->comeBack($this->google->consent($started['url'], true, true, false));
        self::assertStringContainsString('The account is linked', $page->body);
        self::assertStringContainsString(htmlspecialchars(LinkedAccountCalendar::WORDS['scope_missing'], ENT_QUOTES | ENT_HTML5), $page->body);
        $id = $this->signInState($mailbox, $started['signInId'])['linkedAccountId'];
        [$account] = $this->accounts($mailbox);
        self::assertSame(['active', true, 'scope_missing', LinkedAccountCalendar::WORDS['scope_missing']], [$account['state'], $account['calendar']['enabled'], $account['calendar']['state'], $account['calendar']['reason']]);
        self::assertSame([GoogleOAuth::SCOPE, 'scope_missing', 'calendar_scope_not_granted'], array_values($this->db->row('SELECT oauth_scopes, calendar_state, calendar_state_reason FROM linked_accounts')));

        // it cannot be turned on without the scopes: a new sign-in is the way
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['calendar' => ['enabled' => true]]]])['response'];
        self::assertSame(['calendarSignInNeeded', ['calendar']], [$set['notUpdated'][$id]['type'], $set['notUpdated'][$id]['properties']]);

        // Add calendar
        $again = $this->linkWithGoogle($mailbox, ['id' => $id, 'account' => null, 'calendar' => true]);
        self::assertSame(['linked', $id], [$again['status']['state'], $again['status']['linkedAccountId']]);
        self::assertSame(['enabled' => true, 'state' => 'pending'], array_slice($this->accounts($mailbox)[0]['calendar'], 0, 2));
        $signedIn = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mailbox.linked_account_signed_in' ORDER BY id DESC LIMIT 1"), true);
        self::assertSame([GoogleOAuth::CALENDAR_SCOPES, 'scope_missing'], [$signedIn['scopes_added'], $signedIn['was']['calendar']]);

        // the account waiting for a new sign-in says so for the calendar too
        $this->google->revoke(self::CLIENT_ID);
        $this->clock->advance('PT1H');
        $this->jmap($mailbox, 'LinkedAccount/check', ['id' => $id]);
        self::assertSame(['paused', 'sign_in_again'], [$this->accounts($mailbox)[0]['state'], $this->accounts($mailbox)[0]['calendar']['state']]);
        $this->assertNoSecretKept();
    }

    /**
     * #1418 S1: a Gmail account linked with an app password says its calendar needs a sign-in with Google, and Add
     * calendar on it signs it in with Google, mail and calendar both.
     */
    public function testAPasswordGmailAccountGetsItsCalendarBySigningInWithGoogle(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $this->check->logins['imap.gmail.com:993/' . self::ADDRESS] = 'an-app-password';
        $this->check->logins['smtp.gmail.com:465/' . self::ADDRESS] = 'an-app-password';
        $made = $this->jmap($mailbox, 'LinkedAccount/set', ['create' => ['x' => ['address' => self::ADDRESS, 'preset' => 'gmail', 'password' => 'an-app-password']]])['response'];
        $id = $made['created']['x']['id'] ?? self::fail(json_encode($made, JSON_THROW_ON_ERROR));
        self::assertSame(['enabled' => false, 'state' => 'needs_google_sign_in'], array_slice($made['created']['x']['calendar'], 0, 2));
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['calendar/enabled' => true]]])['response'];
        self::assertSame('calendarSignInNeeded', $set['notUpdated'][$id]['type']);

        $again = $this->linkWithGoogle($mailbox, ['id' => $id, 'account' => null, 'calendar' => true]);
        self::assertSame('linked', $again['status']['state']);
        [$account] = $this->accounts($mailbox);
        self::assertSame(['oauth', true, 'pending'], [$account['auth'], $account['calendar']['enabled'], $account['calendar']['state']]);
        self::assertSame(['mailbox.linked_account_created', 'mailbox.linked_account_signed_in', 'mailbox.linked_account_calendar_enabled'], $this->auditActions());
        $this->assertNoSecretKept();
    }

    /** The access token the last connection test logged in with: the fake check names none, so it is read back. */
    private function tokenLastUsed(): string
    {
        $account = $this->services->linkedAccountService()->listAsOwner($this->ownerOf())[0];
        return $this->services->linkedAccountTokens()->accessToken($account);
    }

    private function ownerOf(): Actor
    {
        $row = $this->db->row('SELECT m.id, m.public_id, m.address, t.id AS tid, t.public_id AS tpid FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id ORDER BY m.id LIMIT 1');
        self::assertIsArray($row);
        return Actor::mailbox((int) $row['id'], (string) $row['public_id'], (string) $row['address'], (int) $row['tid'], (string) $row['tpid']);
    }

    /** @return array{0: string, 1: ?string, 2: bool} the state, its reason and whether a sign-in is kept */
    private function stateOf(Mailbox $mailbox): array
    {
        $a = $this->accounts($mailbox)[0];
        return [$a['state'], $a['stateReason'], $a['credentialsHeld']];
    }
}
