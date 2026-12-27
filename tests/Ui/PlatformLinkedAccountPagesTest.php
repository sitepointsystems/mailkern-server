<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\MailServer\Linked\LinkedAccountLimit;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * The operators' Linked accounts page and platform_linked_accounts.* (work item #2240): the most linked accounts a
 * mailbox may have, none until it is set, and how many accounts wait for a place at the mail server. What the limit
 * does to a new account is in LinkedAccountApiTest.
 */
final class PlatformLinkedAccountPagesTest extends AppTestCase
{
    private const string PAGE = '/platform/linked-accounts';
    private const string FORM = '//form[@data-linked-limit-form]';

    private static function text(\DOMXPath $x, string $query): string
    {
        return trim((string) preg_replace('/\s+/', ' ', (string) $x->query($query)->item(0)?->textContent));
    }

    private static function typed(\DOMXPath $x): ?string
    {
        return $x->query('//input[@name="max_per_mailbox"]/@value')->item(0)?->nodeValue;
    }

    public function testAnOperatorSetsAndRemovesTheLimit(): void
    {
        $operator = $this->operatorSession();
        $limit = $this->services->linkedAccountLimit();
        self::assertNull($limit->perMailbox());
        self::assertSame('', self::typed($this->dom($this->browser($operator, 'GET', self::PAGE))));

        foreach (['0', '-3', '2.5', 'many', '10001'] as $bad) {
            $refused = $this->browser($operator, 'POST', self::PAGE, ['max_per_mailbox' => $bad, '_version' => '0']);
            self::assertSame(422, $refused->status, $bad);
            self::assertStringContainsString('whole number from 1 to 10,000', self::text($this->dom($refused), self::FORM));
            self::assertSame($bad, self::typed($this->dom($refused)), 'what was typed stays');
        }
        self::assertNull($limit->perMailbox());

        $saved = $this->browser($operator, 'POST', self::PAGE, ['max_per_mailbox' => ' 25 ', '_version' => '0']);
        self::assertSame([303, self::PAGE], [$saved->status, $saved->headers['Location'] ?? null], $saved->body);
        self::assertSame(25, $limit->perMailbox());
        $page = $this->dom($this->browser($operator, 'GET', self::PAGE));
        self::assertSame('25', self::typed($page));
        self::assertStringContainsString('at most 25 linked accounts', self::text($page, '//*[@data-toast="ok"]'));

        // from the version opened before that save: nothing is overwritten
        $stale = $this->browser($operator, 'POST', self::PAGE, ['max_per_mailbox' => '3', '_version' => '0']);
        self::assertSame(412, $stale->status);
        self::assertStringContainsString('Someone changed this setting', self::text($this->dom($stale), '//*[@data-form-error]'));
        self::assertSame(25, $limit->perMailbox());

        self::assertSame(303, $this->browser($operator, 'POST', self::PAGE, ['max_per_mailbox' => '', '_version' => '1'])->status);
        self::assertNull($limit->perMailbox(), 'empty is no limit');
        self::assertSame(
            [['from' => null, 'to' => 25], ['from' => 25, 'to' => null]],
            array_map(static fn (mixed $d): mixed => json_decode((string) $d, true), $this->db->column("SELECT detail FROM audit_events WHERE action = 'platform_linked_accounts.limit_changed' ORDER BY id")),
        );
    }

    /** RIGHT-1: a tenant's owner and a tenant's key change and read nothing, by the page, the API or a tool. */
    public function testATenantUserCannotSeeOrChangeIt(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        self::assertSame(403, $this->browser($owner, 'GET', self::PAGE)->status);
        self::assertSame(403, $this->browser($owner, 'POST', self::PAGE, ['max_per_mailbox' => '1', '_version' => '0'])->status);
        self::assertStringNotContainsString(self::PAGE, $this->browser($owner, 'GET', '/profile')->body);

        $key = $this->key($tenant, Scope::ALL, 'Tenant key')['actor'];
        self::assertSame(403, $this->call($key, 'platform_linked_accounts.get')->status);
        self::assertSame(403, $this->call($key, 'platform_linked_accounts.update', [], [], ['max_per_mailbox' => 1], ['if-match' => '"v0"'])->status);
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'platform_linked_accounts_update', 'arguments' => ['version' => 0, 'max_per_mailbox' => 1]]], $key);
        self::assertStringNotContainsString('"max_per_mailbox":1', json_encode($answer, JSON_THROW_ON_ERROR));
        self::assertNull($this->services->linkedAccountLimit()->perMailbox());
    }

    public function testTheApiAnswersInItsContract(): void
    {
        $operator = $this->operatorActor();
        $none = $this->call($operator, 'platform_linked_accounts.get');
        self::assertSame([200, null, null, 0], [$none->status, $none->body['max_per_mailbox'], $none->body['sync'], $none->body['version']], 'no mail server, nothing known of the sync');
        $this->assertMatchesResponseSchema('platform_linked_accounts.get', 200, $none->body);
        self::assertSame(428, $this->call($operator, 'platform_linked_accounts.update', [], [], ['max_per_mailbox' => 5])->status);
        self::assertSame(422, $this->call($operator, 'platform_linked_accounts.update', [], [], [], ['if-match' => '"v0"'])->status, 'left out is not no limit');

        $mailServer = new FakeMailboxData();
        $this->services->useMailboxData($mailServer);
        $mailServer->answer(LinkedAccountLimit::STATUS, 200, ['max_synced' => 500, 'synced' => 12, 'waiting' => 0]);
        $set = $this->call($operator, 'platform_linked_accounts.update', [], [], ['max_per_mailbox' => 5], ['if-match' => '"v0"']);
        $this->assertMatchesResponseSchema('platform_linked_accounts.update', 200, $set->body);
        self::assertSame([5, 1, ['max_synced' => 500, 'synced' => 12, 'waiting' => 0]], [$set->body['max_per_mailbox'], $set->body['version'], $set->body['sync']]);
        self::assertSame('"v1"', $set->headers['ETag'] ?? null);
    }

    public function testThePageShowsTheAccountsThatWaitForAPlace(): void
    {
        $operator = $this->operatorSession();
        $mailServer = new FakeMailboxData();
        $this->services->useMailboxData($mailServer);

        $mailServer->answer(LinkedAccountLimit::STATUS, 200, ['max_synced' => 500, 'synced' => 500, 'waiting' => 7]);
        $page = $this->dom($this->browser($operator, 'GET', self::PAGE));
        self::assertStringContainsString('7 active linked accounts wait', self::text($page, '//*[@data-sync-waiting="7"]'));
        self::assertStringContainsString('500 of at most 500', self::text($page, '//*[@data-sync-count]'));

        $mailServer->answer(LinkedAccountLimit::STATUS, 200, ['max_synced' => 500, 'synced' => 12, 'waiting' => 0]);
        self::assertSame(0, $this->dom($this->browser($operator, 'GET', self::PAGE))->query('//*[@data-sync-waiting]')->length);

        // a mail server from before #2240, one that answers something else, and one that is away: the page still opens
        $mailServer->answer(LinkedAccountLimit::STATUS, 404, ['code' => 'not_found']);
        $mailServer->answer(LinkedAccountLimit::STATUS, 200, ['max_synced' => 'many']);
        foreach (['old', 'odd', 'away'] as $case) {
            $mailServer->fail = $case === 'away';
            $r = $this->browser($operator, 'GET', self::PAGE);
            self::assertSame(200, $r->status, $case);
            self::assertSame(1, $this->dom($r)->query('//*[@data-sync-unknown]')->length, $case);
        }
    }
}
