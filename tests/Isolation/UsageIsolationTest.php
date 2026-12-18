<?php

declare(strict_types=1);

namespace Mailkern\Tests\Isolation;

use Mailkern\Http\Response;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Usage\UsageRecorder;

/**
 * Usage never crosses tenants (docs/PLAN.md slice 10): a tenant's key, its members and its pages read only its
 * own counters and limit, through the API, MCP and the admin UI; another tenant's usage does not exist for them
 * (404). Operators see every tenant's. Its key's requests count for itself, never for the tenant it reached for.
 */
final class UsageIsolationTest extends AppTestCase
{
    /**
     * Alpha's count as a number of its own. The bodies also carry random ids and tokens (letters, digits, - and _)
     * that now and then contain these four digits: a match inside a longer run of those characters is no leak.
     */
    private const string BARE_COUNT = '/(?<![A-Za-z0-9_-])7771(?![A-Za-z0-9_-])/';

    public function testATenantSeesOnlyItsOwnUsage(): void
    {
        $a = $this->tenant('Alpha');
        $b = $this->tenant('Beta');
        $recorder = $this->services->usageRecorder();
        $recorder->increment($a->id, UsageRecorder::ACCEPTED, 7771);
        $recorder->increment($b->id, UsageRecorder::ACCEPTED, 42);
        $current = $this->services->tenantService()->get($this->operatorActor(), $a->publicId);
        $this->services->tenantService()->update($this->operatorActor(), $a->publicId, $current->version, ['limits' => ['daily_messages' => 9999]]);
        $keyB = $this->key($b, Scope::ALL, 'Beta key');

        // B's key over HTTP: its own report; A's is not there.
        $own = $this->http('GET', '/v1/usage', $keyB['secret']);
        self::assertSame(200, $own->status, $own->body);
        $this->assertMatchesResponseSchema('usage.list', 200, $own->body);
        self::assertSame($b->publicId, $own->data()['tenant_id']);
        self::assertSame([$b->publicId], array_values(array_unique(array_column($own->data()['data'], 'tenant_id'))));
        self::assertSame(42, $own->data()['totals'][UsageRecorder::ACCEPTED]);
        self::assertNull($own->data()['today']['daily_messages_limit']);
        self::assertDoesNotMatchRegularExpression(self::BARE_COUNT, $own->body);
        self::assertStringNotContainsString($a->publicId, $own->body);
        self::assertSame(404, $this->http('GET', '/v1/usage', $keyB['secret'], null, [], ['tenant' => $a->publicId])->status);
        self::assertSame(200, $this->http('GET', '/v1/usage', $keyB['secret'], null, [], ['tenant' => $b->publicId])->status);

        // B's key over MCP: the same.
        $tool = fn (Actor $actor, array $arguments): array => json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'usage_list', 'arguments' => $arguments]], $actor), JSON_THROW_ON_ERROR), true)['result'];
        self::assertSame(42, $tool($keyB['actor'], [])['structuredContent']['totals'][UsageRecorder::ACCEPTED]);
        self::assertSame(404, $tool($keyB['actor'], ['tenant' => $a->publicId])['structuredContent']['status']);

        // Its key's requests, even those reaching for A, counted for B and never for A.
        self::assertSame(0, $recorder->count($a->id, UsageRecorder::API_REQUESTS, '2026-12-03'));
        self::assertSame(5, $recorder->count($b->id, UsageRecorder::API_REQUESTS, '2026-12-03'));

        // A key without usage:read: refused for its own tenant too.
        $narrow = $this->key($b, [Scope::MESSAGES_READ], 'Narrow key');
        self::assertSame(403, $this->http('GET', '/v1/usage', $narrow['secret'])->status);

        // B's members, every role: their own tenant, named; A's does not exist for them.
        foreach (['owner', 'member', 'viewer'] as $role) {
            $member = $this->actorFor($this->member($b, $role, "beta-$role@example.com"));
            $result = $this->call($member, 'usage.list', [], ['tenant' => $b->publicId]);
            self::assertSame(200, $result->status, $role);
            self::assertSame(42, $result->body['totals'][UsageRecorder::ACCEPTED], $role);
            self::assertSame(404, $this->call($member, 'usage.list', [], ['tenant' => $a->publicId])->status, $role);
            self::assertSame(422, $this->call($member, 'usage.list')->status, "$role: a member names the tenant; there is no all-tenants report for them");
        }

        // The admin UI: B's usage page and sidebar box show B's numbers; A's page is not there.
        $session = $this->signIn($this->member($b, 'viewer', 'beta-ui@example.com'));
        $page = $this->browser($session, 'GET', "/tenants/{$b->publicId}/usage");
        self::assertSame(200, $page->status);
        self::assertSame('42', $this->acceptedTotal($page));
        self::assertStringNotContainsString('7,771', $page->body);
        self::assertDoesNotMatchRegularExpression(self::BARE_COUNT, $page->body);
        self::assertStringNotContainsString('9,999', $page->body);
        self::assertStringNotContainsString($a->publicId, $page->body);
        self::assertSame(404, $this->browser($session, 'GET', "/tenants/{$a->publicId}/usage")->status);
        $messages = $this->browser($session, 'GET', "/tenants/{$b->publicId}/messages");
        self::assertSame(1, $this->dom($messages)->query('//*[@data-usage-box]')->length, 'the sidebar usage box is there');
        self::assertStringNotContainsString('7,771', $messages->body);

        // Operators see every tenant's, or one.
        $operator = $this->operatorActor();
        $all = $this->call($operator, 'usage.list');
        $seen = array_values(array_unique(array_column($all->body['data'], 'tenant_id')));
        sort($seen);
        $expected = [$a->publicId, $b->publicId];
        sort($expected);
        self::assertSame($expected, $seen);
        self::assertSame(7771 + 42, $all->body['totals'][UsageRecorder::ACCEPTED]);
        self::assertSame(9999, $this->call($operator, 'usage.list', [], ['tenant' => $a->publicId])->body['today']['daily_messages_limit']);
        $opPage = $this->browser($this->operatorSession(), 'GET', "/tenants/{$a->publicId}/usage");
        self::assertSame(200, $opPage->status);
        self::assertSame('7,771', $this->acceptedTotal($opPage));

        // The check above can fail: in A's own report the pattern finds the count.
        $ownA = $this->http('GET', '/v1/usage', $this->key($a, Scope::ALL, 'Alpha key')['secret']);
        self::assertMatchesRegularExpression(self::BARE_COUNT, $ownA->body);
    }

    /** The range's accepted messages, as the usage page prints them. */
    private function acceptedTotal(Response $page): ?string
    {
        return $this->dom($page)->query('//*[@data-total="' . UsageRecorder::ACCEPTED . '"]/p[2]')->item(0)?->textContent;
    }
}
