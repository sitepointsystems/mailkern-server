<?php

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\MailboxAppPassword;
use Mailkern\MailServer\MailboxAppPasswordService;

/** The mailbox_app_passwords.* operations (M5.2), nested under their mailbox. The password is in the create answer only. */
final class MailboxAppPasswordController
{
    public function __construct(private readonly MailboxAppPasswordService $appPasswords)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'mailbox_app_passwords.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, [
                'data' => array_map(static fn (MailboxAppPassword $a): array => $a->toApi(), $this->appPasswords->list($r->actor, $r->param('tenant'), $r->param('mailbox'))),
                'next_cursor' => null,
            ]),
            'mailbox_app_passwords.create' => $this->create(...),
            'mailbox_app_passwords.revoke_all' => fn (ApiRequest $r): ApiResult => new ApiResult(200, [
                'object' => 'mailbox_app_passwords_revoked',
                'mailbox_id' => $r->param('mailbox'),
                'revoked' => $this->appPasswords->deleteAll($r->actor, $r->param('tenant'), $r->param('mailbox')),
            ]),
            'mailbox_app_passwords.delete' => function (ApiRequest $r): ApiResult {
                $this->appPasswords->delete($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('app_password'));
                return new ApiResult(204, null);
            },
        ];
    }

    private function create(ApiRequest $r): ApiResult
    {
        $created = $this->appPasswords->create($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->body);
        return new ApiResult(201, ['app_password' => $created['app_password']->toApi(), 'password' => $created['password']]);
    }
}
