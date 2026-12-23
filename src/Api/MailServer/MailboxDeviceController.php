<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\MailboxWebSessions;

/** The mailbox_devices.* operations (#1648): the Mailkern apps signed in to a mailbox, and signing them out. */
final class MailboxDeviceController
{
    public function __construct(private readonly MailboxWebSessions $sessions)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'mailbox_devices.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, [
                'data' => array_map(static fn (array $d): array => [
                    'object' => 'mailbox_device',
                    'id' => $d['id'],
                    'platform' => $d['platform'],
                    'device_name' => $d['device_name'],
                    'created_at' => $d['created_at'],
                    'last_seen_at' => $d['last_seen_at'],
                ], $this->sessions->devices($r->actor, $r->param('tenant'), $r->param('mailbox'))),
                'next_cursor' => null,
            ]),
            'mailbox_devices.sign_out_all' => fn (ApiRequest $r): ApiResult => new ApiResult(200, [
                'object' => 'mailbox_devices_signed_out',
                'mailbox_id' => $r->param('mailbox'),
                'signed_out' => $this->sessions->signOutDevices($r->actor, $r->param('tenant'), $r->param('mailbox')),
            ]),
            'mailbox_devices.sign_out' => function (ApiRequest $r): ApiResult {
                $this->sessions->signOutDevices($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('device'));
                return new ApiResult(204, null);
            },
        ];
    }
}
