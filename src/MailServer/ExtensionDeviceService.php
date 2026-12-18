<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;

/**
 * A mailbox's devices of one of the mail server's extensions (#782; #1427 S5, item #1491): for an extension that
 * declares a device list (its manifest's setup.devices, package ext's API 1.2), the devices it keeps in the mailbox's
 * store, read through its internal call "devices" and removed through "remove". The control plane knows no extension
 * by name: the list's fields and words are the extension's (MailServerExtensions::deviceLists()).
 *
 * An extension the mail server here does not have, or one without a device list, is 404 as for no mailbox, and the
 * mail server is not asked.
 */
final class ExtensionDeviceService
{
    /** A device id: letters and digits, kept in lower case. */
    public const string DEVICE_ID = '/^[a-z0-9]{1,32}$/';
    /** A mailbox keeps at most this many devices of one extension. */
    public const int MAX_DEVICES = 100;

    public function __construct(
        private readonly MailboxDataAccess $access,
        private readonly AuditLog $audit,
        private readonly Extensions\MailServerExtensions $extensions,
    ) {
    }

    /**
     * How the extension's device list is shown; 404 when it has none here.
     *
     * @return array{title: string, help: string, removed: string, fields: list<array{key: string, label: string, kind: string}>}
     */
    public function listOf(string $extension): array
    {
        return $this->extensions->deviceLists()[$extension] ?? throw Failure::notFound('mailbox');
    }

    /**
     * The mailbox's devices of the extension, as it orders them.
     *
     * @return list<array<string, mixed>>
     */
    public function list(Actor $actor, string $tenant, string $mailbox, string $extension): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::MAILBOXES_READ);
        $list = $this->listOf($extension);
        $answer = $this->access->ask('ext/' . $extension . '/' . Extensions\MailServerExtensions::CALL_DEVICES, $o['mailbox']);
        if ($answer['status'] === 404) {
            throw Failure::notFound('mailbox');
        }
        if ($answer['status'] !== 200) {
            throw Failure::unavailable('mail_server_error', 'The mail server could not read the mailbox now. Try again later.');
        }
        $out = [];
        $raw = is_array($answer['body']['devices'] ?? null) ? $answer['body']['devices'] : [];
        foreach (array_slice($raw, 0, self::MAX_DEVICES) as $d) {
            if (!is_array($d) || !is_string($d['id'] ?? null) || preg_match(self::DEVICE_ID, $d['id']) !== 1) {
                continue;
            }
            $fields = [];
            foreach ($list['fields'] as $f) {
                $v = $d[$f['key']] ?? null;
                $fields[$f['key']] = match ($f['kind']) {
                    'time' => MailboxDataAccess::stamp($v),
                    'flag' => $v === true,
                    default => self::orNull($v),
                };
            }
            $out[] = ['object' => 'extension_device', 'id' => $d['id'], 'mailbox_id' => $o['mailbox']['public_id'], 'extension' => $extension, 'fields' => $fields];
        }
        return $out;
    }

    /** Remove a device: the extension forgets it (what that means is the list's removed sentence). */
    public function remove(Actor $actor, string $tenant, string $mailbox, string $extension, string $device): void
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::MAILBOXES_WRITE);
        $this->listOf($extension);
        $device = strtolower($device);
        if (preg_match(self::DEVICE_ID, $device) !== 1) {
            throw Failure::notFound('extension_device');
        }
        $answer = $this->access->ask('ext/' . $extension . '/' . Extensions\MailServerExtensions::CALL_REMOVE, $o['mailbox'], ['device' => $device]);
        if ($answer['status'] === 404) {
            throw Failure::notFound('extension_device');
        }
        if ($answer['status'] !== 200) {
            throw Failure::unavailable('mail_server_error', 'The mail server could not change the mailbox now. Try again later.');
        }
        $this->audit->record($actor, $o['tenant']->id, 'mailbox.extension_device_removed', 'mailbox', $o['mailbox']['public_id'], ['extension' => $extension, 'device' => $device]);
    }

    private static function orNull(mixed $v): ?string
    {
        $s = MailboxDataAccess::text($v, 1024);
        return $s === '' ? null : $s;
    }
}
