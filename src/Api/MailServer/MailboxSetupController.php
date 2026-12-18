<?php

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\ClientSetup\ClientPorts;
use Mailkern\MailServer\ClientSetup\SetupProfiles;

/**
 * The mailbox_setup.* operations (work item #728), nested under their mailbox: what to type into a program, and a
 * one-time link to an Apple profile for one device. The link makes no app password until it is opened.
 */
final class MailboxSetupController
{
    public function __construct(private readonly SetupProfiles $profiles, private readonly ClientPorts $ports)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'mailbox_setup.get' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->profiles->setup($r->actor, $r->param('tenant'), $r->param('mailbox'), $this->ports)),
            'mailbox_setup.profile_link' => fn (ApiRequest $r): ApiResult => new ApiResult(201, $this->profiles->createLink($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->body)),
        ];
    }
}
