<?php

declare(strict_types=1);

namespace Mailkern\Api\Smtp;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Messages\Message;
use Mailkern\Smtp\SmtpService;

/**
 * The smtp.* operations (slice 11), called with the API key an SMTP client signed in with: smtp.auth says which
 * tenant the key sends for, smtp.submit stores a message. Haraka called them until M2.8; the mail server takes the
 * same keys through its internal API (MailServer\InternalApi), and these stay for any other SMTP front end.
 */
final class SmtpController
{
    public function __construct(private readonly SmtpService $smtp)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'smtp.auth' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->smtp->auth($r->actor)),
            'smtp.submit' => $this->submit(...),
        ];
    }

    private function submit(ApiRequest $r): ApiResult
    {
        $result = $this->smtp->submit($r->actor, $r->body);
        $tenant = (string) $r->actor->tenantPublicId;
        return new ApiResult(201, [
            'id' => $result['submission_id'],
            'object' => 'submission',
            'created' => $result['created'],
            'messages' => array_map(static fn (Message $m): array => $m->toApi($tenant), $result['messages']),
        ]);
    }
}
