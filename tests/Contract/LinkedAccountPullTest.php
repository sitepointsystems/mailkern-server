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
use Mailkern\MailServer\Linked\LinkedAccountPull;
use Mailkern\MailServer\Mailbox;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Fakes\FakeLinkedAccountCheck;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The linked accounts' pull (#1032, slice L2), as mk-mail calls it on the internal API: GET
 * /internal/v1/linked-accounts/pull lists what to pull and serve (no secret), POST .../{id}/secret hands an active
 * account's password over for the sign-in (only while it is to be pulled, never audited), and POST .../{id}/pause
 * pauses an account the pull cannot go on with, with its reason, audited by the system: never a silent stop.
 */
final class LinkedAccountPullTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string MAILBOX_PW = 'mailkern-mailbox-password';
    private const string APP_PASSWORD = 'linked-app-password-never-shown-4567';
    private const string ADDRESS = 'person@gmail.example';

    private OpenApi $spec;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $check = new FakeLinkedAccountCheck();
        foreach (['imap.gmail.com:993', 'smtp.gmail.com:465'] as $server) {
            $check->logins["$server/" . self::ADDRESS] = self::APP_PASSWORD;
        }
        $this->services->useLinkedAccountCheck($check);
        $this->spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
    }

    public function testTheListNamesWhatToPullAndServeWithoutSecrets(): void
    {
        self::assertSame(['linked_accounts' => []], $this->listed()->data());
        $mailbox = $this->mailbox();
        $id = $this->link($mailbox);
        $r = $this->listed();
        self::assertSame(200, $r->status, $r->body);
        $this->assertSchema($r, 'internalLinkedAccountsPull');
        self::assertStringNotContainsString(self::APP_PASSWORD, $r->body);
        $store = (string) $this->db->value('SELECT store_id FROM linked_accounts WHERE public_id = ?', [$id]);
        self::assertSame([[
            'id' => $id, 'tenant_store_id' => $mailbox->tenantStoreId, 'mailbox_store_id' => $mailbox->storeId, 'store_id' => $store,
            'address' => self::ADDRESS, 'imap' => ['host' => 'imap.gmail.com', 'port' => 993],
            'smtp' => ['host' => 'smtp.gmail.com', 'port' => 465, 'security' => 'tls'], 'display_name' => null, 'username' => self::ADDRESS, 'auth' => 'password',
            'history_months' => 12, 'state' => 'active', 'version' => 1, 'quota' => ['bytes' => 5_000_000, 'messages' => 0],
        ]], $r->data()['linked_accounts']);

        // a paused account is still listed (its mail is served), as paused; so is one whose mailbox is paused
        $this->setState($mailbox, $id, 'paused');
        self::assertSame('paused', $this->listed()->data()['linked_accounts'][0]['state']);
        $this->setState($mailbox, $id, 'active');
        self::assertSame('active', $this->listed()->data()['linked_accounts'][0]['state']);
        $this->db->execute("UPDATE mailboxes SET state = 'paused' WHERE store_id = ?", [$mailbox->storeId]);
        self::assertSame('paused', $this->listed()->data()['linked_accounts'][0]['state']);
        // a deleted mailbox's are not
        $this->db->execute('UPDATE mailboxes SET deleted_at = NOW(3) WHERE store_id = ?', [$mailbox->storeId]);
        self::assertSame(['linked_accounts' => []], $this->listed()->data());
    }

    /** #1199: the copies share one allowance of 10 GiB, never more than the mailbox's quota, also without one. */
    public function testTheQuotaIsTheAllowanceOfAllTheCopies(): void
    {
        $mailbox = $this->mailbox();
        $this->link($mailbox);
        $quota = function (?int $bytes, ?int $messages) use ($mailbox): array {
            $this->db->execute('UPDATE mailboxes SET quota_bytes = ?, quota_messages = ? WHERE store_id = ?', [$bytes, $messages, $mailbox->storeId]);
            return $this->listed()->data()['linked_accounts'][0]['quota'];
        };
        $gib = 1024 * 1024 * 1024;
        self::assertSame(10 * $gib, LinkedAccountPull::ALLOWANCE_BYTES);
        self::assertSame(['bytes' => 10 * $gib, 'messages' => 0], $quota(null, null), 'a mailbox without a quota gets the allowance');
        self::assertSame(['bytes' => 10 * $gib, 'messages' => 0], $quota(50 * $gib, null), 'never more than the allowance');
        self::assertSame(['bytes' => 2 * $gib, 'messages' => 0], $quota(2 * $gib, null), 'never more than the quota');
        self::assertSame(['bytes' => 10 * $gib, 'messages' => 5000], $quota(null, 5000), 'the message quota counts all the copies too');
    }

    public function testThePasswordIsHandedOverOnlyWhileTheAccountIsPulled(): void
    {
        $mailbox = $this->mailbox();
        $id = $this->link($mailbox);
        $r = $this->secret($id);
        self::assertSame(200, $r->status, $r->body);
        self::assertSame(['password' => self::APP_PASSWORD], $r->data());
        self::assertSame('no-store', $r->headers['Cache-Control'] ?? $r->headers['cache-control'] ?? null);
        $this->assertSchema($r, 'internalLinkedAccountSecret');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM audit_events WHERE detail LIKE ?', ['%' . self::APP_PASSWORD . '%']));

        $this->setState($mailbox, $id, 'paused');
        self::assertSame([404, 'no_secret'], $this->answer($this->secret($id)));
        $this->setState($mailbox, $id, 'active');
        self::assertSame(200, $this->secret($id)->status);
        $this->db->execute("UPDATE mailboxes SET state = 'paused' WHERE store_id = ?", [$mailbox->storeId]);
        self::assertSame([404, 'no_secret'], $this->answer($this->secret($id)), 'not for a paused mailbox');

        self::assertSame([404, 'not_found'], $this->answer($this->secret('lnk_00000000000000000000000000')));
        self::assertSame(401, $this->internal('POST', "/internal/v1/linked-accounts/$id/secret", '{}', 'mailkern-wrong-service-token-0123456789abcdef')->status);
        self::assertSame(404, $this->internal('POST', "/internal/v1/linked-accounts/$id/secret", '{}', port: 8080)->status, 'not on the public port');
        self::assertSame(401, $this->internal('GET', '/internal/v1/linked-accounts/pull', '', 'mailkern-wrong-service-token-0123456789abcdef')->status);
    }

    /** #1067: each read is logged with the account's id only, and the first read past 30 in an hour is a warning. */
    public function testAReadOfThePasswordIsLoggedWithTheIdOnly(): void
    {
        $log = fopen('php://memory', 'w+b');
        self::assertIsResource($log);
        $this->services->useLogger(new Logger('debug', $log));
        $this->clock->set(new \DateTimeImmutable('2026-12-15 10:00:00', new \DateTimeZone('UTC')));
        $mailbox = $this->mailbox();
        $id = $this->link($mailbox);
        $lines = static function () use ($log): array {
            rewind($log);
            return array_values(array_filter(array_map(static fn (string $l): mixed => json_decode($l, true), explode("\n", (string) stream_get_contents($log)))));
        };
        $reads = static fn (array $lines, string $message): array => array_values(array_filter($lines, static fn (array $l): bool => $l['message'] === $message));

        self::assertSame(200, $this->secret($id)->status);
        self::assertSame([['level' => 'info', 'message' => 'linked account secret read', 'linked_account' => $id, 'kind' => 'password']],
            array_map(static fn (array $l): array => array_diff_key($l, ['time' => true]), $reads($lines(), 'linked account secret read')));
        // a refused read is not one
        $this->setState($mailbox, $id, 'paused');
        self::assertSame(404, $this->secret($id)->status);
        $this->setState($mailbox, $id, 'active');
        self::assertCount(1, $reads($lines(), 'linked account secret read'));

        for ($i = 2; $i <= 30; $i++) {
            self::assertSame(200, $this->secret($id)->status);
        }
        self::assertSame([], $reads($lines(), 'linked account secret read more often than a pull needs'), 'not at 30');
        self::assertSame(200, $this->secret($id)->status, 'never refused');
        $warned = $reads($lines(), 'linked account secret read more often than a pull needs');
        self::assertCount(1, $warned);
        self::assertSame(['warning', $id, 31, 30], [$warned[0]['level'], $warned[0]['linked_account'], $warned[0]['reads_this_hour'], $warned[0]['limit']]);
        self::assertSame(200, $this->secret($id)->status);
        self::assertCount(1, $reads($lines(), 'linked account secret read more often than a pull needs'), 'once in the hour');
        self::assertCount(32, $reads($lines(), 'linked account secret read'));

        // the next hour counts anew
        $this->clock->advance('PT1H');
        for ($i = 1; $i <= 30; $i++) {
            $this->secret($id);
        }
        self::assertCount(1, $reads($lines(), 'linked account secret read more often than a pull needs'));

        // the password is in no line at all, and the reads name no address or login (the address is the login here)
        rewind($log);
        self::assertStringNotContainsString(self::APP_PASSWORD, (string) stream_get_contents($log));
        foreach (array_merge($reads($lines(), 'linked account secret read'), $warned) as $line) {
            self::assertStringNotContainsString(self::ADDRESS, json_encode($line, JSON_THROW_ON_ERROR));
        }
    }

    public function testThePullPausesAnAccountWithItsReasonAndAPersonResumesIt(): void
    {
        $mailbox = $this->mailbox();
        $id = $this->link($mailbox);
        $r = $this->pause($id, 'sign_in_refused');
        self::assertSame(200, $r->status, $r->body);
        $this->assertSchema($r, 'internalLinkedAccountPause');
        self::assertSame(['state' => 'paused', 'state_reason' => 'sign_in_refused'], $r->data());
        $event = $this->db->row("SELECT actor_type, detail FROM audit_events WHERE action = 'mailbox.linked_account_paused' ORDER BY id DESC LIMIT 1");
        self::assertNotNull($event);
        self::assertSame('system', $event['actor_type']);
        self::assertSame(['linked_account' => $id, 'reason' => 'sign_in_refused'], json_decode((string) $event['detail'], true));

        // the person sees why, over JMAP as in the console
        $got = $this->jmap($mailbox, 'LinkedAccount/get', ['ids' => [$id], 'properties' => ['state', 'stateReason']]);
        self::assertSame([['id' => $id, 'state' => 'paused', 'stateReason' => 'sign_in_refused']], $got['response']['list']);
        // a second pause keeps the first reason; nothing is audited again
        self::assertSame(['state' => 'paused', 'state_reason' => 'sign_in_refused'], $this->pause($id, 'quota_full')->data());
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.linked_account_paused'"));

        // a resume makes it pulled again
        $this->setState($mailbox, $id, 'active');
        self::assertSame(200, $this->secret($id)->status);
        self::assertSame(['state' => 'paused', 'state_reason' => 'quota_full'], $this->pause($id, 'quota_full')->data());

        self::assertSame(422, $this->pause($id, 'because')->status, 'only the reasons of the contract');
        self::assertSame([404, 'not_found'], $this->answer($this->pause('lnk_00000000000000000000000000', 'quota_full')));
    }

    public function testTheGoClientsExampleListMatchesTheContract(): void
    {
        $file = dirname(__DIR__, 2) . '/mailserver/internal/controlplane/testdata/linked-pull.json';
        $errors = (new SchemaValidator())->errors(json_decode((string) file_get_contents($file), false, 16, JSON_THROW_ON_ERROR), $this->spec->operation('internalLinkedAccountsPull')->responses['200'] ?? []);
        self::assertSame([], $errors);
    }

    private function mailbox(): Mailbox
    {
        $tenant = $this->tenant('Mail Co');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'mail.example.com', Actor::system());
        return $directory->addMailbox($tenant, 'one@mail.example.com', self::MAILBOX_PW, Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
    }

    /** Links the Gmail account to the mailbox over its JMAP session; its id. */
    private function link(Mailbox $mailbox): string
    {
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['create' => ['new' => ['address' => self::ADDRESS, 'preset' => 'gmail', 'password' => self::APP_PASSWORD]]]);
        return (string) $set['response']['created']['new']['id'];
    }

    private function setState(Mailbox $mailbox, string $id, string $state): void
    {
        $set = $this->jmap($mailbox, 'LinkedAccount/set', ['update' => [$id => ['state' => $state]]]);
        self::assertNull($set['response']['notUpdated'] ?? null, json_encode($set, JSON_THROW_ON_ERROR));
    }

    /** @param array<string, mixed> $args @return array<string, mixed> */
    private function jmap(Mailbox $mailbox, string $method, array $args): array
    {
        $r = $this->internal('POST', '/internal/v1/linked-accounts/jmap', json_encode([
            'mailbox' => ['address' => $mailbox->address, 'store' => ['tenant' => $mailbox->tenantStoreId, 'mailbox' => $mailbox->storeId]],
            'method' => $method,
            'arguments' => (object) ($args + ['accountId' => 'm1']),
        ], JSON_THROW_ON_ERROR));
        self::assertSame(200, $r->status, $r->body);
        return $r->data();
    }

    private function listed(): Response
    {
        return $this->internal('GET', '/internal/v1/linked-accounts/pull', '');
    }

    private function secret(string $id): Response
    {
        return $this->internal('POST', "/internal/v1/linked-accounts/$id/secret", '{}');
    }

    private function pause(string $id, string $reason): Response
    {
        return $this->internal('POST', "/internal/v1/linked-accounts/$id/pause", json_encode(['reason' => $reason], JSON_THROW_ON_ERROR));
    }

    private function internal(string $method, string $path, string $body, string $token = self::TOKEN, int $port = InternalApi::DEFAULT_PORT): Response
    {
        $headers = ['authorization' => 'Bearer ' . $token, 'content-type' => 'application/json'];
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $headers, [], $body, [], [], '172.18.0.5', $port));
    }

    private function assertSchema(Response $r, string $operation): void
    {
        $errors = (new SchemaValidator())->errors(json_decode($r->body, false, 16, JSON_THROW_ON_ERROR), $this->spec->operation($operation)->responses['200'] ?? []);
        self::assertSame([], $errors, $r->body);
    }

    /** @return array{0: int, 1: ?string} */
    private function answer(Response $response): array
    {
        return [$response->status, $response->data()['code'] ?? null];
    }
}
