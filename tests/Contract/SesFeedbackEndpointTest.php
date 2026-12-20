<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Kernel\Services;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * Work item #785: where an SES connection's SNS feedback is subscribed to. A copy of a database (a test server from a
 * production import) inherits the other installation's confirmed subscription and never subscribes itself; the
 * connection now keeps the origin it was subscribed to, its page warns when that is not this installation, and
 * "Subscribe this installation too" adds a subscription without touching the other one.
 */
final class SesFeedbackEndpointTest extends AppTestCase
{
    use SendingFixtures;

    private const string HERE = 'https://test.mailkern.example';
    private const string ELSEWHERE = 'https://app.mailkern.example';

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['PUBLIC_URL' => self::HERE . '/']), $this->clock);
    }

    /** @return array{0: \Mailkern\Tenants\Tenant, 1: string, 2: string} the tenant, its connection, the API path */
    private function connection(): array
    {
        $tenant = $this->tenant('Acme');
        $setup = $this->readyToSend($tenant);
        return [$tenant, $setup['connection'], "/v1/tenants/{$tenant->publicId}/ses-connections/{$setup['connection']}"];
    }

    /** As a copied database has it: the other installation's subscription, confirmed. */
    private function copiedFrom(string $connection, ?string $endpoint): void
    {
        $this->db->execute(
            "UPDATE ses_connections SET feedback_endpoint = ?, feedback_subscription_arn = 'arn:aws:sns:eu-west-1:444455556666:mailkern-feedback:prod', feedback_subscribed_at = '2026-11-01 10:00:00.000', feedback_confirmed_at = '2026-11-01 10:00:05.000' WHERE public_id = ?",
            [$endpoint, $connection],
        );
    }

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    /** @return list<string> */
    private function values(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($x->query($query) ?: []));
    }

    /** @return list<string> the endpoints SNS was asked to subscribe */
    private function subscribed(RecordingSesClient $aws): array
    {
        return array_values(array_map(static fn (array $c): string => (string) $c['args']['Endpoint'], array_filter($aws->calls, static fn (array $c): bool => $c['operation'] === 'Subscribe')));
    }

    public function testASubscriptionKeepsWhereItGoesAndSaysItIsHere(): void
    {
        [$tenant, , $path] = $this->connection();
        $got = $this->http('GET', $path, $this->key($tenant, [Scope::SES_CONNECTIONS_READ])['secret']);
        self::assertSame(200, $got->status, $got->body);
        $this->assertMatchesResponseSchema('ses_connections.get', 200, $got->data());
        self::assertSame(['pending_confirmation', self::HERE, true], [$got->data()['feedback_subscription'], $got->data()['feedback_endpoint'], $got->data()['feedback_endpoint_here']]);
        self::assertStringNotContainsString('/v1/feedback/ses/', (string) $got->data()['feedback_endpoint'], 'the origin only, never the token');
    }

    public function testACopiedDatabaseIsToldAndSubscribesThisInstallationToo(): void
    {
        [$tenant, $connection, $path] = $this->connection();
        $this->copiedFrom($connection, self::ELSEWHERE);
        $aws = RecordingSesClient::scripted();
        $this->services->useSesApis($aws);
        $reader = $this->key($tenant, [Scope::SES_CONNECTIONS_READ], 'Reader')['secret'];

        $got = $this->http('GET', $path, $reader)->data();
        self::assertSame(['confirmed', self::ELSEWHERE, false], [$got['feedback_subscription'], $got['feedback_endpoint'], $got['feedback_endpoint_here']]);
        $list = $this->http('GET', "/v1/tenants/{$tenant->publicId}/ses-connections", $reader)->data();
        self::assertFalse($list['data'][0]['feedback_endpoint_here']);
        // a check alone does not subscribe again: the subscription is confirmed (the reason for this item)
        $this->http('POST', "$path/check", $this->key($tenant, [Scope::SES_CONNECTIONS_READ, Scope::SES_CONNECTIONS_WRITE], 'Checker')['secret']);
        self::assertSame([], $this->subscribed($aws));

        // a reader may not subscribe; it changes the tenant's AWS account
        $refused = $this->http('POST', "$path/subscribe-feedback", $reader);
        self::assertSame(403, $refused->status);
        $this->assertMatchesResponseSchema('ses_connections.subscribe_feedback', 403, $refused->data());

        $writer = $this->key($tenant, [Scope::SES_CONNECTIONS_READ, Scope::SES_CONNECTIONS_WRITE], 'Writer')['secret'];
        $done = $this->http('POST', "$path/subscribe-feedback", $writer);
        self::assertSame(200, $done->status, $done->body);
        $this->assertMatchesResponseSchema('ses_connections.subscribe_feedback', 200, $done->data());
        self::assertSame(['pending_confirmation', self::HERE, true], [$done->data()['feedback_subscription'], $done->data()['feedback_endpoint'], $done->data()['feedback_endpoint_here']]);
        $token = (string) $this->db->value('SELECT feedback_token FROM ses_connections WHERE public_id = ?', [$connection]);
        self::assertSame([self::HERE . '/v1/feedback/ses/' . $token], $this->subscribed($aws), 'one Subscribe, to this installation; nothing is unsubscribed');
        self::assertNotContains('Unsubscribe', array_column($aws->calls, 'operation'));

        $audit = $this->db->row("SELECT detail FROM audit_events WHERE action = 'ses_connection.feedback_subscribed'");
        self::assertNotNull($audit);
        $detail = (array) json_decode((string) $audit['detail'], true);
        self::assertSame(['endpoint' => self::HERE, 'before' => self::ELSEWHERE], array_intersect_key($detail, ['endpoint' => 1, 'before' => 1]));
        self::assertStringNotContainsString($token, (string) $audit['detail']);
    }

    public function testNotKnownWhereSaysSoAndOffersIt(): void
    {
        [$tenant, $connection, $path] = $this->connection();
        $this->copiedFrom($connection, null);
        $got = $this->http('GET', $path, $this->key($tenant, [Scope::SES_CONNECTIONS_READ])['secret'])->data();
        self::assertSame([null, null], [$got['feedback_endpoint'], $got['feedback_endpoint_here']]);

        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $page = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/ses-connections/$connection"));
        self::assertSame(['unknown'], $this->values($page, '//*[@data-feedback-elsewhere]/@data-feedback-elsewhere'));
        self::assertSame(1, $page->query('//form[@data-subscribe-feedback-form]')->length);
    }

    public function testThePageWarnsAndOnlyThoseWhoMayChangeItSeeTheButton(): void
    {
        [$tenant, $connection] = $this->connection();
        $this->copiedFrom($connection, self::ELSEWHERE);
        $aws = RecordingSesClient::scripted();
        $this->services->useSesApis($aws);
        $at = "/tenants/{$tenant->publicId}/ses-connections/$connection";

        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $seen = $this->dom($this->browser($viewer, 'GET', $at));
        self::assertSame(['elsewhere'], $this->values($seen, '//*[@data-feedback-elsewhere]/@data-feedback-elsewhere'));
        self::assertStringContainsString(self::ELSEWHERE, implode(' ', $this->texts($seen, '//*[@data-feedback-endpoint]')));
        self::assertSame(0, $seen->query('//form[@data-subscribe-feedback-form]')->length, 'a viewer changes nothing');
        $this->browser($viewer, 'POST', "$at/subscribe-feedback");
        self::assertSame([], $this->subscribed($aws));

        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(1, $page->query('//form[@data-subscribe-feedback-form]')->length);
        $posted = $this->browser($owner, 'POST', "$at/subscribe-feedback");
        self::assertSame([303, $at], [$posted->status, $posted->headers['Location'] ?? null]);
        self::assertCount(1, $this->subscribed($aws));
        $after = $this->dom($this->browser($owner, 'GET', $at));
        self::assertStringContainsString('Subscribed this installation too', implode(' ', $this->texts($after, '//*[@data-toast]')));
        self::assertSame(0, $after->query('//*[@data-feedback-elsewhere]')->length, 'here now: no warning');
        self::assertStringContainsString('(this installation)', implode(' ', $this->texts($after, '//*[@data-feedback-goes-to]')));
    }

    public function testWithoutItsOwnAddressOrATopicItIsRefused(): void
    {
        [$tenant, $connection, $path] = $this->connection();
        $writer = $this->key($tenant, [Scope::SES_CONNECTIONS_READ, Scope::SES_CONNECTIONS_WRITE], 'Writer')['secret'];
        $this->db->execute('UPDATE ses_connections SET sns_topic_arn = NULL WHERE public_id = ?', [$connection]);
        $noTopic = $this->http('POST', "$path/subscribe-feedback", $writer);
        self::assertSame([409, 'feedback_not_configured'], [$noTopic->status, $noTopic->data()['code'] ?? null]);

        // an installation that does not know its own address
        $this->services = new Services($this->configWith(['PUBLIC_URL' => '']), $this->clock);
        $this->services->useSesApis(RecordingSesClient::scripted());
        $writer = $this->key($tenant, [Scope::SES_CONNECTIONS_READ, Scope::SES_CONNECTIONS_WRITE], 'Writer 2')['secret'];
        $none = $this->http('POST', "$path/subscribe-feedback", $writer);
        self::assertSame([409, 'no_public_url'], [$none->status, $none->data()['code'] ?? null]);
        $this->assertMatchesResponseSchema('ses_connections.subscribe_feedback', 409, $none->data());
        self::assertNull($this->http('GET', $path, $writer)->data()['feedback_endpoint_here'], 'this installation\'s own address is not known');
    }

    public function testTheOriginIsKeptPlain(): void
    {
        self::assertSame('https://app.example.com', \Mailkern\SesConnections\SesConnection::origin('HTTPS://App.Example.com/'));
        self::assertSame('https://app.example.com:8443', \Mailkern\SesConnections\SesConnection::origin('https://app.example.com:8443/some/path?q=1'));
    }
}
