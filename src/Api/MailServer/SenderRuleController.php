<?php

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\MailServer\MailDirectory;
use Mailkern\MailServer\SenderRuleService;

/** sender_rules.list, .create and .delete (M1.11 part 3): the allow and block lists, nested under their tenant. */
final class SenderRuleController
{
    public function __construct(private readonly SenderRuleService $rules)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'sender_rules.list' => function (ApiRequest $r): ApiResult {
                $mailbox = $r->query['mailbox_id'] ?? null;
                if ($mailbox === '') {
                    $mailbox = null;
                }
                if ($mailbox !== null && (!is_string($mailbox) || !Ids::valid($mailbox, MailDirectory::MAILBOX_PREFIX))) {
                    throw Failure::field('/mailbox_id', 'format', 'mailbox_id is a mailbox id (mbx_…).');
                }
                return new ApiResult(200, ['data' => $this->rules->list($r->actor, $r->param('tenant'), $mailbox), 'next_cursor' => null]);
            },
            'sender_rules.create' => fn (ApiRequest $r): ApiResult => new ApiResult(201, $this->rules->create($r->actor, $r->param('tenant'), is_array($r->body) ? $r->body : [])),
            'sender_rules.delete' => function (ApiRequest $r): ApiResult {
                $this->rules->delete($r->actor, $r->param('tenant'), $r->param('rule'));
                return new ApiResult(204, null);
            },
        ];
    }
}
