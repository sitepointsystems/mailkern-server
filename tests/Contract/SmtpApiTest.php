<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Usage\UsageRecorder;

/**
 * The SMTP intake's two operations over HTTP (slice 11), as Haraka called them until M2.8: the client's AUTH
 * password as the Bearer token, and answers that match the OpenAPI description.
 */
final class SmtpApiTest extends AppTestCase
{
    use SendingFixtures;

    public function testAuthAnswersOnlyAKeyWithTheSmtpScope(): void
    {
        $tenant = $this->tenant();
        $smtp = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');

        $ok = $this->http('POST', '/v1/smtp/auth', $smtp['secret']);
        self::assertSame(200, $ok->status, $ok->body);
        $this->assertMatchesResponseSchema('smtp.auth', 200, $ok->body);
        self::assertSame(['object' => 'smtp_auth', 'tenant_id' => $tenant->publicId, 'api_key_id' => $smtp['id'], 'api_key_name' => 'mailkern-smtp', 'domains' => null], $ok->data());

        $noScope = $this->http('POST', '/v1/smtp/auth', $this->key($tenant, array_values(array_diff(Scope::ALL, [Scope::SMTP_SEND])), 'mailkern-no-smtp')['secret']);
        self::assertSame([403, 'missing_scope'], [$noScope->status, $noScope->data()['code']]);
        $this->assertMatchesResponseSchema('smtp.auth', 403, $noScope->body);

        $wrong = $this->http('POST', '/v1/smtp/auth', 'mk_' . str_repeat('0', 48));
        self::assertSame([401, 'unauthenticated'], [$wrong->status, $wrong->data()['code']]);
        self::assertSame(401, $this->http('POST', '/v1/smtp/auth')->status, 'no key at all');

        // A deleted key stops signing in at once.
        $this->services->apiKeyService()->delete($this->operatorActor(), $tenant->publicId, $smtp['id']);
        self::assertSame(401, $this->http('POST', '/v1/smtp/auth', $smtp['secret'])->status);

        // A person's session is not a key, an owner's or an operator's alike.
        foreach ([$this->signIn($this->member($tenant, 'owner')), $this->operatorSession()] as $session) {
            $refused = $this->httpAs($session, 'POST', '/v1/smtp/auth');
            self::assertSame([403, 'api_key_required'], [$refused->status, $refused->data()['code']]);
        }
    }

    public function testAuthListsTheDomainsOfARestrictedKey(): void
    {
        $tenant = $this->tenant();
        $setup = $this->readyToSend($tenant);
        $created = $this->services->apiKeyService()->create($this->operatorActor(), $tenant->publicId, ['name' => 'mailkern-restricted', 'scopes' => [Scope::SMTP_SEND], 'domains' => [$setup['domain']]]);

        $ok = $this->http('POST', '/v1/smtp/auth', $created['secret']);
        self::assertSame(['news-published.example'], $ok->data()['domains']);
        $this->assertMatchesResponseSchema('smtp.auth', 200, $ok->body);
    }

    public function testSubmitStoresTheMessageAndAnswers201(): void
    {
        $tenant = $this->tenant();
        $setup = $this->readyToSend($tenant);
        $smtp = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');

        $stored = $this->http('POST', '/v1/smtp/messages', $smtp['secret'], ['from' => $setup['from'], 'to' => ['a@example.org', 'b@example.org'], 'raw' => "From: {$setup['from']}\r\nSubject: SMTP\r\n\r\nHello"]);
        self::assertSame(201, $stored->status, $stored->body);
        $this->assertMatchesResponseSchema('smtp.submit', 201, $stored->body);
        self::assertCount(2, $stored->data()['messages']);
        self::assertSame(['queued', 'queued'], array_column($stored->data()['messages'], 'state'));
        self::assertSame(2, $this->services->usageRecorder()->count($tenant->id, UsageRecorder::SMTP_MESSAGES, '2026-12-03'));

        // The intake's calls are calls with a key: they count as API requests too (README, Usage).
        self::assertSame(1, $this->services->usageRecorder()->count($tenant->id, UsageRecorder::API_REQUESTS, '2026-12-03'));
    }

    public function testSubmitRefusalsAreProblemsTheIntakeCanMapToSmtpReplies(): void
    {
        $tenant = $this->tenant();
        $setup = $this->readyToSend($tenant);
        $smtp = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');

        $mismatch = $this->http('POST', '/v1/smtp/messages', $smtp['secret'], ['from' => $setup['from'], 'to' => ['a@example.org'], 'raw' => "From: x@other.example\r\n\r\nx"]);
        self::assertSame([422, 'validation_failed', '/raw'], [$mismatch->status, $mismatch->data()['code'], $mismatch->data()['errors'][0]['pointer'] ?? null]);
        $this->assertMatchesResponseSchema('smtp.submit', 422, $mismatch->body);

        $unknown = $this->http('POST', '/v1/smtp/messages', $smtp['secret'], ['from' => 'news@unknown.example', 'to' => ['a@example.org'], 'raw' => "From: news@unknown.example\r\n\r\nx"]);
        self::assertSame(422, $unknown->status);
        self::assertStringContainsString('is not one of this tenant\'s sending domains', $unknown->data()['errors'][0]['message']);

        // The schema takes only the envelope and the message.
        $extra = $this->http('POST', '/v1/smtp/messages', $smtp['secret'], ['from' => $setup['from'], 'to' => ['a@example.org'], 'raw' => "From: {$setup['from']}\r\n\r\nx", 'scheduled_at' => '2026-12-10T10:00:00Z']);
        self::assertSame(422, $extra->status);

        $writer = $this->http('POST', '/v1/smtp/messages', $this->key($tenant, [Scope::MESSAGES_WRITE], 'mailkern-writer')['secret'], ['from' => $setup['from'], 'to' => ['a@example.org'], 'raw' => "From: {$setup['from']}\r\n\r\nx"]);
        self::assertSame([403, 'missing_scope'], [$writer->status, $writer->data()['code']]);

        $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $this->services->tenantRepository()->find($tenant->publicId)?->version, ['status' => 'suspended']);
        $blocked = $this->http('POST', '/v1/smtp/messages', $smtp['secret'], ['from' => $setup['from'], 'to' => ['a@example.org'], 'raw' => "From: {$setup['from']}\r\n\r\nx"]);
        self::assertSame([409, 'sending_blocked'], [$blocked->status, $blocked->data()['code']]);
        $this->assertMatchesResponseSchema('smtp.submit', 409, $blocked->body);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages'));
    }
}
