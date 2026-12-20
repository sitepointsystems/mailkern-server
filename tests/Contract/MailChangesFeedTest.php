<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Db\Connection;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\MailChanges;
use Mailkern\MailServer\MailChangesPruneTask;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The mail server's change feed, GET /internal/v1/changes (work item #1548, slice S1): a cursor that never skips a
 * change, even one whose transaction commits after a later one; `latest` and `reset`; the prune; only on the
 * internal port with the service token; every answer as the contract describes it.
 */
final class MailChangesFeedTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string TENANT = '0f8fad5b-d9cb-469f-a165-70867728950e';
    private const string OTHER_TENANT = '2c1b7a5e-3f4d-4e6a-9b8c-1d2e3f4a5b6c';
    private const string MAILBOX = '7c9e6679-7425-40de-944b-e07fc1f90ae7';

    private OpenApi $spec;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        // the feed's own connection, so a change is recorded in a transaction of the connection that writes it
        $this->db = $this->services->db();
        $this->spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
    }

    private function internal(string $path, ?string $token = self::TOKEN, ?int $port = InternalApi::DEFAULT_PORT): Response
    {
        $h = $token === null ? [] : ['authorization' => 'Bearer ' . $token];
        [$path, $qs] = array_pad(explode('?', $path, 2), 2, '');
        parse_str($qs, $query);
        return $this->services->httpKernel()->handle(new Request('GET', $path, 'int-' . bin2hex(random_bytes(4)), $h, $query, '', [], [], '172.18.0.5', $port));
    }

    /** @return array{changes: list<array<string, mixed>>, next_cursor: int, more: bool, reset: bool} */
    private function feed(string $after, ?int $limit = null): array
    {
        $r = $this->internal('/internal/v1/changes?after=' . $after . ($limit === null ? '' : "&limit=$limit"));
        self::assertSame(200, $r->status, $r->body);
        self::assertSame('no-store', $r->headers['Cache-Control'] ?? null);
        $errors = (new SchemaValidator())->errors(json_decode($r->body, false, 512, JSON_THROW_ON_ERROR), $this->spec->operation('internalChanges')->responses['200'] ?? []);
        self::assertSame([], $errors, json_encode($errors) . " $r->body");
        /** @var array{changes: list<array<string, mixed>>, next_cursor: int, more: bool, reset: bool} */
        return $r->data();
    }

    private function record(string $kind, string $tenant = self::TENANT, ?string $mailbox = null, ?string $domain = null, ?string $address = null): int
    {
        $changes = $this->services->mailChanges();
        return $this->db->transaction(fn (): int => $changes->record($kind, $tenant, $mailbox, $domain, $address));
    }

    /** A second connection to the same database, for a transaction that stays open while this one commits. */
    private function otherConnection(): Connection
    {
        return (new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock))->db();
    }

    /** @param list<array<string, mixed>> $changes @return list<int> */
    private static function ids(array $changes): array
    {
        return array_map(static fn (array $c): int => (int) $c['id'], $changes);
    }

    public function testChangesComeInOrderWithOnlyWhatChanged(): void
    {
        self::assertSame(['changes' => [], 'next_cursor' => 0, 'more' => false, 'reset' => false], $this->feed('0'));
        $this->record(MailChanges::MAILBOX_CREDENTIALS, mailbox: self::MAILBOX);
        $this->record(MailChanges::ALIAS_ADDED, mailbox: self::MAILBOX, address: 'sales@example.com');
        $this->record(MailChanges::DOMAIN_CHANGED, domain: 'example.com');
        $this->record(MailChanges::TENANT_CHANGED, self::OTHER_TENANT);
        $all = $this->feed('0');
        self::assertSame([
            ['id' => 1, 'kind' => 'mailbox.credentials', 'tenant_store_id' => self::TENANT, 'mailbox_store_id' => self::MAILBOX, 'domain' => null, 'address' => null],
            ['id' => 2, 'kind' => 'alias.added', 'tenant_store_id' => self::TENANT, 'mailbox_store_id' => self::MAILBOX, 'domain' => null, 'address' => 'sales@example.com'],
            ['id' => 3, 'kind' => 'domain.changed', 'tenant_store_id' => self::TENANT, 'mailbox_store_id' => null, 'domain' => 'example.com', 'address' => null],
            ['id' => 4, 'kind' => 'tenant.changed', 'tenant_store_id' => self::OTHER_TENANT, 'mailbox_store_id' => null, 'domain' => null, 'address' => null],
        ], $all['changes']);
        self::assertSame([4, false, false], [$all['next_cursor'], $all['more'], $all['reset']]);
        // from a cursor, only what came after it; at the head, nothing
        self::assertSame([3, 4], self::ids($this->feed('2')['changes']));
        self::assertSame(['changes' => [], 'next_cursor' => 4, 'more' => false, 'reset' => false], $this->feed('4'));
    }

    public function testALimitPagesThroughWithMore(): void
    {
        for ($i = 0; $i < 5; $i++) {
            $this->record(MailChanges::TENANT_CHANGED);
        }
        $first = $this->feed('0', 2);
        self::assertSame([[1, 2], 2, true], [self::ids($first['changes']), $first['next_cursor'], $first['more']]);
        $second = $this->feed('2', 2);
        self::assertSame([[3, 4], 4, true], [self::ids($second['changes']), $second['next_cursor'], $second['more']]);
        $last = $this->feed('4', 2);
        self::assertSame([[5], 5, false], [self::ids($last['changes']), $last['next_cursor'], $last['more']]);
        self::assertCount(5, $this->feed('0')['changes'], 'the default limit is 500');
    }

    /**
     * The test that bites: ids 41 and 42, with 42 committed first. A plain `id > after` would hand out 42, move the
     * cursor past 41 and never see it. The feed stops before the gap, and the next answer has 41 and 42.
     */
    public function testAChangeCommittedLateIsNotSkipped(): void
    {
        $this->record(MailChanges::TENANT_CHANGED);
        self::assertSame(1, $this->feed('0')['next_cursor']);
        $other = $this->otherConnection();
        $other->pdo()->beginTransaction();
        try {
            // the slow transaction takes id 2 and has not committed
            $other->insert('mail_changes', ['kind' => MailChanges::MAILBOX_CREDENTIALS, 'tenant_store_id' => self::TENANT, 'mailbox_store_id' => self::MAILBOX, 'created_at' => $other->now()]);
            // id 3 commits first
            self::assertSame(3, $this->record(MailChanges::DOMAIN_CHANGED, domain: 'example.com'));
            $held = $this->feed('1');
            self::assertSame(['changes' => [], 'next_cursor' => 1, 'more' => false, 'reset' => false], $held);
            $this->clock->advance('PT9S');
            self::assertSame([], $this->feed('1')['changes'], 'a gap before a change younger than 10 s is held');
            $other->pdo()->commit();
        } finally {
            if ($other->pdo()->inTransaction()) {
                $other->pdo()->rollBack();
            }
        }
        $late = $this->feed('1');
        self::assertSame([[2, 3], 3], [self::ids($late['changes']), $late['next_cursor']]);
        self::assertSame('mailbox.credentials', $late['changes'][0]['kind']);
    }

    /** A gap older than 10 s was an insert rolled back: it is passed over, and the changes after it come. */
    public function testARolledBackGapIsPassedOverAfterTenSeconds(): void
    {
        $this->record(MailChanges::TENANT_CHANGED);
        $changes = $this->services->mailChanges();
        try {
            $this->db->transaction(function () use ($changes): never {
                $changes->record(MailChanges::MAILBOX_ACCESS, self::TENANT, self::MAILBOX);
                throw new \RuntimeException('the change failed');
            });
        } catch (\RuntimeException) {
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_changes WHERE id = 2'), 'a rolled-back change leaves no row');
        $this->record(MailChanges::SHARING_CHANGED);
        self::assertSame([[], 1], [$this->feed('1')['changes'], $this->feed('1')['next_cursor']]);
        $this->clock->advance('PT10S');
        $passed = $this->feed('1');
        self::assertSame([[3], 3], [self::ids($passed['changes']), $passed['next_cursor']]);
    }

    public function testLatestIsTheHeadWithoutChanges(): void
    {
        self::assertSame(['changes' => [], 'next_cursor' => 0, 'more' => false, 'reset' => false], $this->feed('latest'));
        for ($i = 0; $i < 3; $i++) {
            $this->record(MailChanges::TENANT_CHANGED);
        }
        self::assertSame(['changes' => [], 'next_cursor' => 3, 'more' => false, 'reset' => false], $this->feed('latest'));
        // a head behind a gap that may still be filled stays before it
        $other = $this->otherConnection();
        $other->pdo()->beginTransaction();
        try {
            $other->insert('mail_changes', ['kind' => MailChanges::TENANT_CHANGED, 'tenant_store_id' => self::TENANT, 'created_at' => $other->now()]);
            $this->record(MailChanges::TENANT_CHANGED);
            self::assertSame(3, $this->feed('latest')['next_cursor']);
        } finally {
            $other->pdo()->rollBack();
        }
    }

    /** A cursor beyond the head (a restored database) or before the oldest change kept (pruned) answers reset. */
    public function testAnUnknownCursorAnswersReset(): void
    {
        self::assertSame(['changes' => [], 'next_cursor' => 0, 'more' => false, 'reset' => true], $this->feed('7'), 'an empty table, a cursor from before');
        for ($i = 0; $i < 3; $i++) {
            $this->record(MailChanges::TENANT_CHANGED);
        }
        self::assertSame(['changes' => [], 'next_cursor' => 3, 'more' => false, 'reset' => true], $this->feed('4'));
        $this->clock->advance('PT25H');
        $this->record(MailChanges::TENANT_CHANGED);
        self::assertSame('removed 3', (new MailChangesPruneTask($this->services->mailChanges()))->run($this->clock->now()));
        self::assertSame(['changes' => [], 'next_cursor' => 4, 'more' => false, 'reset' => true], $this->feed('1'), 'changes 2 and 3 are gone');
        self::assertFalse($this->feed('4')['reset'], 'the head a reset gives is good: polling on does not reset again');
        self::assertSame(4, $this->feed('latest')['next_cursor'], 'the ids pruned are no gap to wait at');
        // the cursor just before the oldest change kept is still good
        self::assertSame([4], self::ids($this->feed('3')['changes']));
    }

    public function testThePruneKeepsADayAndAlwaysTheNewest(): void
    {
        $this->record(MailChanges::TENANT_CHANGED);
        $this->record(MailChanges::TENANT_CHANGED);
        $prune = new MailChangesPruneTask($this->services->mailChanges());
        self::assertSame(3600, $prune->intervalSeconds());
        $this->clock->advance('PT23H59M');
        self::assertSame('removed 0', $prune->run($this->clock->now()));
        $this->clock->advance('PT2M');
        self::assertSame('removed 1', $prune->run($this->clock->now()), 'the newest stays, so the head survives');
        self::assertSame([2], array_map(intval(...), $this->db->column('SELECT id FROM mail_changes')));
        self::assertSame(['changes' => [], 'next_cursor' => 2, 'more' => false, 'reset' => false], $this->feed('2'));
        $names = array_map(static fn ($t): string => $t->name(), (fn (): array => $this->tasks)->call($this->services->scheduler()));
        self::assertContains('mail_changes.prune', $names);
    }

    public function testOnlyTheInternalPortWithTheTokenServesIt(): void
    {
        $this->record(MailChanges::TENANT_CHANGED);
        $unknown = $this->http('GET', '/v1/nothing-here');
        foreach ([null, 8080] as $port) {
            $r = $this->internal('/internal/v1/changes?after=0', port: $port);
            self::assertSame(404, $r->status, "port $port");
            self::assertSame($unknown->data()['code'], $r->data()['code']);
        }
        foreach ([null, '', 'mailkern-wrong-token-0123456789abcdef0123', self::TOKEN . 'x'] as $token) {
            $r = $this->internal('/internal/v1/changes?after=0', $token);
            self::assertSame(401, $r->status, var_export($token, true));
            self::assertStringNotContainsString(self::TENANT, $r->body);
        }
        // without a service token set, the internal API, and the feed with it, does not exist
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => '']), $this->clock);
        self::assertSame(404, $this->internal('/internal/v1/changes?after=0')->status);
    }

    public function testACursorOrLimitOutOfItsFormIsRefused(): void
    {
        foreach (['', '-1', '01', '1.5', 'abc', 'LATEST', '1234567890123456789'] as $after) {
            $r = $this->internal('/internal/v1/changes?after=' . rawurlencode($after));
            self::assertSame(422, $r->status, "after=$after");
            self::assertSame('/after', $r->data()['errors'][0]['pointer'] ?? null);
        }
        self::assertSame(422, $this->internal('/internal/v1/changes')->status, 'after is required');
        foreach (['0', '501', '-1', 'ten', '1e2'] as $limit) {
            $r = $this->internal('/internal/v1/changes?after=0&limit=' . $limit);
            self::assertSame(422, $r->status, "limit=$limit");
            self::assertSame('/limit', $r->data()['errors'][0]['pointer'] ?? null);
        }
        foreach ([422 => $this->internal('/internal/v1/changes?after=x')] as $status => $r) {
            $errors = (new SchemaValidator())->errors(json_decode($r->body, false, 512, JSON_THROW_ON_ERROR), $this->spec->operation('internalChanges')->responses[(string) $status] ?? []);
            self::assertSame([], $errors);
        }
    }

    /** A row says what changed in the form its kind has, and only inside the change's own transaction. */
    public function testRecordHoldsEachKindToItsForm(): void
    {
        $changes = $this->services->mailChanges();
        try {
            $changes->record(MailChanges::TENANT_CHANGED, self::TENANT);
            self::fail('outside a transaction');
        } catch (\LogicException $e) {
            self::assertStringContainsString('inside the transaction', $e->getMessage());
        }
        $wrong = [
            ['mailbox.renamed', self::TENANT, null, null, null],
            [MailChanges::TENANT_CHANGED, 'tnt_01', null, null, null],
            [MailChanges::TENANT_CHANGED, strtoupper(self::TENANT), null, null, null],
            [MailChanges::TENANT_CHANGED, self::TENANT, self::MAILBOX, null, null],
            [MailChanges::MAILBOX_CREDENTIALS, self::TENANT, null, null, null],
            [MailChanges::MAILBOX_CREDENTIALS, self::TENANT, 'not-a-store-id', null, null],
            [MailChanges::MAILBOX_CREDENTIALS, self::TENANT, self::MAILBOX, null, 'one@example.com'],
            [MailChanges::MAILBOX_CREATED, self::TENANT, self::MAILBOX, null, null],
            [MailChanges::MAILBOX_CREATED, self::TENANT, self::MAILBOX, null, 'One@Example.com'],
            [MailChanges::ALIAS_ADDED, self::TENANT, self::MAILBOX, null, 'no-at-sign'],
            [MailChanges::DOMAIN_CHANGED, self::TENANT, null, null, null],
            [MailChanges::DOMAIN_CHANGED, self::TENANT, null, 'Example.com', null],
            [MailChanges::DKIM_CHANGED, self::TENANT, null, 'example', null],
            [MailChanges::SHARING_CHANGED, self::TENANT, null, 'example.com', null],
        ];
        foreach ($wrong as $i => [$kind, $tenant, $mailbox, $domain, $address]) {
            try {
                $this->db->transaction(fn (): int => $changes->record($kind, $tenant, $mailbox, $domain, $address));
                self::fail("case $i was recorded");
            } catch (\InvalidArgumentException) {
            }
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_changes'));
        // every kind the contract names can be recorded, and no other
        $enum = $this->spec->document()['components']['schemas']['Changes']['properties']['changes']['items']['properties']['kind']['enum'];
        self::assertSame($enum, array_keys(MailChanges::KINDS));
        foreach (MailChanges::KINDS as $kind => $shape) {
            $this->record($kind, self::TENANT, $shape['mailbox'] ? self::MAILBOX : null, $shape['domain'] ? 'example.com' : null, $shape['address'] ? 'new@example.com' : null);
        }
        self::assertCount(count(MailChanges::KINDS), $this->feed('0')['changes']);
        // the table holds nothing but what changed: no password, hash, name or value column
        $columns = $this->db->column('SELECT COLUMN_NAME FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? ORDER BY ORDINAL_POSITION', ['mail_changes']);
        self::assertSame(['id', 'kind', 'tenant_store_id', 'mailbox_store_id', 'domain', 'address', 'created_at'], $columns);
    }

    /**
     * S5: what a mailbox's logins are now, so mk-mail ends exactly the sessions a credentials change revoked: when the
     * password changed and the app passwords' selectors, never a hash; 404 for a mailbox that is not live.
     */
    public function testTheCredentialsOfAMailbox(): void
    {
        $actor = $this->operatorActor();
        $tenant = $this->tenant('Credentials Co');
        $this->services->mailDomainService()->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => 'mailkern-first-password']);
        $app = $this->services->mailboxAppPasswordService()->create($actor, $tenant->publicId, $mailbox->publicId, ['name' => 'Phone']);
        $storeTenant = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]);
        $storeMailbox = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE id = ?', [$mailbox->id]);
        $path = "/internal/v1/stores/$storeTenant/mailboxes/$storeMailbox/credentials";

        $r = $this->internal($path);
        self::assertSame(200, $r->status, $r->body);
        $errors = (new SchemaValidator())->errors(json_decode($r->body, false, 512, JSON_THROW_ON_ERROR), $this->spec->operation('internalMailboxCredentials')->responses['200'] ?? []);
        self::assertSame([], $errors, $r->body);
        self::assertSame([substr($app['password'], 0, 4)], $r->data()['app_passwords']);
        self::assertStringNotContainsString('$argon2', $r->body);
        self::assertSame('no-store', $r->headers['Cache-Control'] ?? null);

        self::assertSame(401, $this->internal($path, null)->status, 'without the token');
        self::assertSame(404, $this->internal($path, port: 8080)->status, 'on another port');
        self::assertSame(404, $this->internal("/internal/v1/stores/$storeTenant/mailboxes/$storeTenant/credentials")->status);
        $this->services->mailboxService()->delete($actor, $tenant->publicId, $mailbox->publicId);
        self::assertSame(404, $this->internal($path)->status, 'a deleted mailbox is not live');
    }
}
