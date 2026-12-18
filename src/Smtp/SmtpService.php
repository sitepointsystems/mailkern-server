<?php

declare(strict_types=1);

namespace Mailkern\Smtp;

use Mailkern\ApiKeys\ApiKeyRepository;
use Mailkern\Domains\DomainRepository;
use Mailkern\Kernel\Failure;
use Mailkern\Messages\Message;
use Mailkern\Messages\MessageService;
use Mailkern\Tenancy\Actor;

/**
 * SMTP intake (slice 11; docs/PLAN.md section 2). Since M2.8 the SMTP server is the mail server mk-mail, which asks
 * this through its internal API (MailServer\InternalApi: the login and the outbound call); before, Haraka asked it
 * over the public API (smtp.auth and smtp.submit, which stay).
 *
 * - auth: a client's AUTH password is an API key, already checked to be valid (401 otherwise) and to hold
 *   smtp:send (403 missing_scope otherwise); this says which tenant it sends for and from which domains.
 * - submit: the message as the client sent it, with the envelope. MessageService::sendSmtp stores it in one
 *   transaction (one body, one message per recipient, the dispatch jobs, the audit event, the usage count), so
 *   when this returns, the message is safe and the SMTP server may answer 250.
 */
final class SmtpService
{
    public function __construct(
        private readonly MessageService $messages,
        private readonly ApiKeyRepository $keys,
        private readonly DomainRepository $domains,
    ) {
    }

    /** @return array{object: string, tenant_id: string, api_key_id: string, api_key_name: string, domains: list<string>|null} */
    public function auth(Actor $actor): array
    {
        $key = $actor->isApiKey() && $actor->tenantId !== null ? $this->keys->find($actor->publicId, $actor->tenantId) : null;
        if ($key === null) {
            throw Failure::forbidden('api_key_required', 'Only an API key can do this: SMTP submission signs in with an API key as its password.');
        }
        $domains = null;
        if ($key->domainRestricted) {
            // The live ones: a deleted domain sends nothing.
            $live = array_filter($this->domains->byPublicIds($key->tenantId, $key->domainIds), static fn (array $d): bool => !$d['deleted']);
            $domains = array_values(array_map(static fn (array $d): string => $d['domain'], $live));
            sort($domains);
        }
        return [
            'object' => 'smtp_auth',
            'tenant_id' => (string) $actor->tenantPublicId,
            'api_key_id' => $key->publicId,
            'api_key_name' => $key->name,
            'domains' => $domains,
        ];
    }

    /**
     * @param array<string, mixed> $input from, to, raw
     * @return array{submission_id: string, created: bool, messages: list<Message>}
     */
    public function submit(Actor $actor, array $input, ?string $idempotencyKey = null): array
    {
        return $this->messages->sendSmtp($actor, $input, $idempotencyKey);
    }
}
