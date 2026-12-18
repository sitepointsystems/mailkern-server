<?php

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\SpamPolicyService;

/** spam_policy.get and spam_policy.update (M1.11 part 2), nested under their tenant; the version is the ETag. */
final class SpamPolicyController
{
    public function __construct(private readonly SpamPolicyService $policies)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'spam_policy.get' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->policies->get($r->actor, $r->param('tenant'))->toApi($r->param('tenant'))),
            'spam_policy.update' => fn (ApiRequest $r): ApiResult => ApiResult::resource(
                $this->policies->update($r->actor, $r->param('tenant'), $r->ifMatchVersion(), $r->body)->toApi($r->param('tenant')),
            ),
        ];
    }
}
