<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\Connection;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Actor;

/**
 * The one settings document of a mailbox (work item #2235, step one of the server slice of the plan "settings sync
 * across the webmail and the apps", #2233): the look and layout choices that follow the mailbox from device to device.
 *
 * - Only the signed-in mailbox reads and saves it, and only its own: the document is found by who asks, never by an id
 *   that was sent. The tenant's people have no way to it, as it says whom the user reads and what they search for.
 * - A save replaces the whole document. What it may hold and how large it is: MailboxSettingsRules.
 * - Its version goes up by one with each change; saving the same settings again changes nothing.
 * - A save names the version it was made from. When that is not the saved one, it is refused (412 version_mismatch) and
 *   nothing changes, so two devices never overwrite each other unseen.
 * - It goes with the mailbox when that is erased, on its own or with its domain or tenant (the foreign keys of migration
 *   0074). A mailbox that is only deleted keeps it, so a restore brings it back. It is in every backup of the database.
 * - Saves are not audited and not logged: the document is the user's own taste, and holds addresses and search words.
 *
 * Its one door is the mailbox's own JMAP session (MailboxSettingsJmap, work item #2236).
 */
final class MailboxSettingsService
{
    public function __construct(private readonly Connection $db)
    {
    }

    public function get(Actor $mailbox): MailboxSettings
    {
        self::requireMailbox($mailbox);
        $row = $this->db->row('SELECT version, settings, updated_at FROM mailbox_settings WHERE mailbox_id = ? AND tenant_id = ?', [$mailbox->id, $mailbox->tenantId]);
        if ($row === null) {
            return new MailboxSettings(0, new \stdClass(), null);
        }
        $settings = json_decode((string) $row['settings'], false, 64, JSON_THROW_ON_ERROR);
        \assert($settings instanceof \stdClass);
        return new MailboxSettings((int) $row['version'], $settings, (string) $row['updated_at']);
    }

    /**
     * @param int $version the version the settings were made from, as get() or save() gave it; 0 when nothing was saved
     * @param array<array-key, mixed> $settings the whole document, decoded with objects as arrays
     */
    public function save(Actor $mailbox, int $version, array $settings): MailboxSettings
    {
        self::requireMailbox($mailbox);
        $json = MailboxSettingsRules::clean($settings);
        return $this->db->transaction(function () use ($mailbox, $version, $json): MailboxSettings {
            // the mailbox's row is locked, so two devices save one after the other, the first document included
            $this->db->row('SELECT id FROM mailboxes WHERE id = ? AND tenant_id = ? AND deleted_at IS NULL FOR UPDATE', [$mailbox->id, $mailbox->tenantId])
                ?? throw Failure::notFound('mailbox');
            $row = $this->db->row('SELECT version, settings FROM mailbox_settings WHERE mailbox_id = ? FOR UPDATE', [$mailbox->id]);
            if ((int) ($row['version'] ?? 0) !== $version) {
                throw Failure::preconditionFailed('The saved settings are not the version these were made from: another device saved since. Read them again first.');
            }
            if ($row === null) {
                $this->db->insert('mailbox_settings', ['mailbox_id' => $mailbox->id, 'tenant_id' => $mailbox->tenantId, 'version' => 1, 'settings' => $json, 'updated_at' => $this->db->now()]);
            } elseif ($row['settings'] !== $json) {
                $this->db->execute('UPDATE mailbox_settings SET version = version + 1, settings = ?, updated_at = ? WHERE mailbox_id = ?', [$json, $this->db->now(), $mailbox->id]);
            }
            return $this->get($mailbox);
        });
    }

    private static function requireMailbox(Actor $actor): void
    {
        if (!$actor->isMailbox() || $actor->tenantId === null) {
            throw new \InvalidArgumentException('Only a mailbox reads and saves its own settings.');
        }
    }
}
