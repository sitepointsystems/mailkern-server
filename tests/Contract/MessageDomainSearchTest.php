<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Messages\MessageDomainBackfillTask;
use Mailkern\Messages\MessageService;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * Work item #872, slice S3 (QA report 6, rest): the message search by the domain part of a recipient, by its keyed
 * hash (to_domain_hash, 0055), in the search text and as the filter to_domain. The whole domain, exactly; within the
 * tenant only; a message from before 0055 once the backfill (S2) has reached it.
 */
final class MessageDomainSearchTest extends AppTestCase
{
    use SendingFixtures;

    /** @return array{0: \Mailkern\Tenants\Tenant, 1: string} the tenant and a read key */
    private function sent(): array
    {
        $tenant = $this->tenant('Acme');
        $this->readyToSend($tenant);
        $operator = $this->operatorActor();
        $this->sendAs($operator, $tenant, ['to' => ['reader@example.org', 'boss@Example.ORG'], 'subject' => 'To the org']);
        $this->sendAs($operator, $tenant, ['to' => ['someone@mail.example.org'], 'subject' => 'To a subdomain']);
        $this->sendAs($operator, $tenant, ['to' => ['friend@example.net'], 'subject' => 'Elsewhere']);
        return [$tenant, $this->key($tenant, [Scope::MESSAGES_READ])['secret']];
    }

    /** @return list<string> the subjects of a messages.list answer, with each recipient's own message */
    private function subjects(\Mailkern\Http\Response $r): array
    {
        self::assertSame(200, $r->status, $r->body);
        $s = array_map(static fn (array $m): string => (string) $m['subject'], $r->data()['data']);
        sort($s);
        return $s;
    }

    public function testADomainFindsEveryRecipientAtItAndNoOther(): void
    {
        [$tenant, $key] = $this->sent();
        $path = "/v1/tenants/{$tenant->publicId}/messages";
        foreach (['example.org', '@example.org', 'EXAMPLE.org', ' example.org '] as $q) {
            $r = $this->http('GET', $path, $key, query: ['q' => $q]);
            $this->assertMatchesResponseSchema('messages.list', 200, $r->body);
            self::assertSame(['To the org', 'To the org'], $this->subjects($r), "q=$q: both recipients at example.org, not the subdomain");
        }
        self::assertSame(['To a subdomain'], $this->subjects($this->http('GET', $path, $key, query: ['q' => 'mail.example.org'])));
        self::assertSame(['To the org', 'To the org'], $this->subjects($this->http('GET', $path, $key, query: ['to_domain' => 'example.org'])));
        self::assertSame(['Elsewhere'], $this->subjects($this->http('GET', $path, $key, query: ['to_domain' => '@Example.NET'])));
        // never a part of a domain or a longer one (the text search, on the subject and the from address, finds none)
        foreach (['ample.org', 'example.or', 'example.org.uk'] as $part) {
            self::assertSame([], $this->subjects($this->http('GET', $path, $key, query: ['q' => $part])), $part);
        }
        // the text search still works beside it: a subject
        self::assertSame(['Elsewhere'], $this->subjects($this->http('GET', $path, $key, query: ['q' => 'Elsewhere'])));
        // a to_domain that is not a domain is said
        $bad = $this->http('GET', $path, $key, query: ['to_domain' => 'not a domain']);
        self::assertSame([422, '/to_domain'], [$bad->status, $bad->data()['errors'][0]['pointer'] ?? null]);
    }

    public function testOnlyTheTenantsOwnMessages(): void
    {
        [$tenant] = $this->sent();
        $other = $this->tenant('Other');
        $this->readyToSend($other, 'other-published.example');
        $this->sendAs($this->operatorActor(), $other, ['from' => 'news@other-published.example', 'to' => ['x@example.org'], 'subject' => 'Theirs']);
        $mine = $this->http('GET', "/v1/tenants/{$tenant->publicId}/messages", $this->key($tenant, [Scope::MESSAGES_READ], 'Mine')['secret'], query: ['to_domain' => 'example.org']);
        self::assertNotContains('Theirs', $this->subjects($mine));
        $theirs = $this->http('GET', "/v1/tenants/{$other->publicId}/messages", $this->key($other, [Scope::MESSAGES_READ], 'Theirs')['secret'], query: ['to_domain' => 'example.org']);
        self::assertSame(['Theirs'], $this->subjects($theirs));
    }

    public function testAnOldMessageIsFoundOnceTheBackfillReachedIt(): void
    {
        [$tenant, $key] = $this->sent();
        $path = "/v1/tenants/{$tenant->publicId}/messages";
        $this->db->execute('UPDATE messages SET to_domain_hash = NULL WHERE tenant_id = ?', [$tenant->id]);
        self::assertSame([], $this->subjects($this->http('GET', $path, $key, query: ['q' => 'example.org'])), 'as before 0055');
        (new MessageDomainBackfillTask($this->db, $this->services->encryptor(), $this->services->lookupHasher()))->run($this->clock->now());
        self::assertSame(['To the org', 'To the org'], $this->subjects($this->http('GET', $path, $key, query: ['q' => 'example.org'])));
    }

    public function testTheMessagesPageSearchesADomain(): void
    {
        [$tenant] = $this->sent();
        $session = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $x = $this->dom($this->browser($session, 'GET', "/tenants/{$tenant->publicId}/messages", query: ['q' => '@example.org']));
        $rows = array_map(static fn (\DOMNode $n): string => trim((string) $n->textContent), iterator_to_array($x->query('//tr[@data-row]/td[2]') ?: []));
        self::assertSame(['To the org', 'To the org'], $rows);
    }

    public function testWhatCountsAsADomain(): void
    {
        self::assertSame('example.org', MessageService::recipientDomain('@Example.Org'));
        if (function_exists('idn_to_ascii')) {
            self::assertSame('xn--bcher-kva.example', MessageService::recipientDomain('bücher.example'), 'as Email::canonical gives it on send');
        }
        foreach (['', 'example', 'a@b.example', '@@example.org', 'exa mple.org', str_repeat('a', 250) . '.org'] as $no) {
            self::assertNull(MessageService::recipientDomain($no), $no);
        }
    }
}
