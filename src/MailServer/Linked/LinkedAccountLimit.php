<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Fields;
use Mailkern\Kernel\Time;
use Mailkern\MailServer\MailboxData;
use Mailkern\MailServer\MailServerUnavailable;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;

/**
 * How many linked accounts a mailbox may have (work item #2240): a setting of the platform's operators, null for no
 * limit, which it is until one of them sets it. LinkedAccountService reads it at every new account, so a change counts
 * at once. A lower limit removes and stops nothing: a mailbox at or over it only cannot link another.
 *
 * The operators' answer also has how many accounts the mail server syncs at once and how many wait for a place
 * (mailserver/internal/linked/status.go). That ceiling is the mail server's own setting, MK_MAIL_LINKED_MAX_SYNCED.
 */
final class LinkedAccountLimit
{
    /** mk-mail's list holds no more accounts than this (LinkedAccountPull::MAX_LISTED), so a higher limit means none. */
    public const int HIGHEST = LinkedAccountPull::MAX_LISTED;
    public const string STATUS = 'linked-accounts/status';

    public function __construct(
        private readonly Connection $db,
        private readonly AuditLog $audit,
        /** mk-mail's internal port; null without a mail server. */
        private readonly ?MailboxData $mailServer,
    ) {
    }

    /** The most linked accounts a mailbox may have now; null for no limit. */
    public function perMailbox(): ?int
    {
        $max = $this->db->value('SELECT max_per_mailbox FROM platform_linked_accounts WHERE id = 1');
        return $max === null ? null : (int) $max;
    }

    /** @return array<string, mixed> the setting and the mail server's sync, for a platform operator */
    public function get(Actor $actor): array
    {
        Access::requireOperator($actor);
        return $this->toApi();
    }

    /**
     * Sets the limit, or takes it away with null, from the version seen.
     *
     * @param array<string, mixed> $input max_per_mailbox
     * @return array<string, mixed>
     */
    public function update(Actor $actor, ?int $version, array $input): array
    {
        Access::requireOperator($actor);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag; "v0" when nothing was set yet) so a concurrent change is not overwritten.');
        }
        $f = (new Fields($input))->only(['max_per_mailbox']);
        $max = $input['max_per_mailbox'] ?? null;
        if (!$f->has('max_per_mailbox')) {
            $f->error('max_per_mailbox', 'required', 'Give the most linked accounts per mailbox, or null for no limit.');
        } elseif ($max !== null && (!is_int($max) || $max < 1 || $max > self::HIGHEST)) {
            $f->error('max_per_mailbox', 'range', 'The limit is a whole number from 1 to ' . number_format(self::HIGHEST) . ', or empty for no limit.');
        }
        $f->done();
        $this->db->transaction(function () use ($actor, $version, $max): void {
            $this->db->execute('INSERT IGNORE INTO platform_linked_accounts (id) VALUES (1)');
            $row = $this->db->row('SELECT max_per_mailbox, version FROM platform_linked_accounts WHERE id = 1 FOR UPDATE') ?? throw new \LogicException('The linked accounts setting is not found.');
            if ((int) $row['version'] !== $version) {
                throw Failure::preconditionFailed("The linked accounts setting changed since version $version; it is at version {$row['version']}. Load it again.");
            }
            $before = $row['max_per_mailbox'] === null ? null : (int) $row['max_per_mailbox'];
            if ($before === $max) {
                return;
            }
            $this->db->update('platform_linked_accounts', ['max_per_mailbox' => $max, 'version' => $version + 1, 'updated_at' => $this->db->now(), 'updated_by_label' => $actor->labelIn(null)], ['id' => 1]);
            $this->audit->record($actor, null, 'platform_linked_accounts.limit_changed', 'platform', 'linked_accounts', ['from' => $before, 'to' => $max]);
        });
        return $this->toApi();
    }

    /** @return array<string, mixed> */
    private function toApi(): array
    {
        $row = $this->db->row('SELECT * FROM platform_linked_accounts WHERE id = 1') ?? ['max_per_mailbox' => null, 'version' => 0];
        $saved = (int) $row['version'] > 0;
        return [
            'object' => 'platform_linked_accounts',
            'max_per_mailbox' => $row['max_per_mailbox'] === null ? null : (int) $row['max_per_mailbox'],
            'sync' => $this->sync(),
            'version' => (int) $row['version'],
            'updated_at' => $saved ? Time::api((string) $row['updated_at']) : null,
            'updated_by' => $saved ? (string) $row['updated_by_label'] : null,
        ];
    }

    /**
     * What the mail server says of its sync; null when there is none, it does not answer, or it is from before #2240.
     *
     * @return array{max_synced: int, synced: int, waiting: int}|null
     */
    private function sync(): ?array
    {
        try {
            $answer = $this->mailServer?->post(self::STATUS, []);
        } catch (MailServerUnavailable) {
            return null;
        }
        if ($answer === null || $answer['status'] !== 200) {
            return null;
        }
        $out = [];
        foreach (['max_synced', 'synced', 'waiting'] as $name) {
            $n = $answer['body'][$name] ?? null;
            if (!is_int($n) || $n < 0) {
                return null;
            }
            $out[$name] = $n;
        }
        return $out;
    }
}
