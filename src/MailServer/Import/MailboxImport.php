<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

use Mailkern\Kernel\Time;

/**
 * An import of mail into a mailbox as the resource shows it (M8.5): its source, its state, the sign-in code while one
 * is waiting, and its progress, with the Online Archive's messages apart (#1117: archive_messages, of messages). Never the sealed sign-in handle or refresh token: token_held only says whether one is
 * kept. brings is what it brings (#1147 S4: mail, and contacts; #1697: calendar and notes), and progress.contacts,
 * .calendar and .notes the counts of those kinds, null for an import that does not bring them.
 */
final readonly class MailboxImport
{
    public const string WAITING_FOR_SIGN_IN = 'waiting_for_sign_in';
    public const string QUEUED = 'queued';
    public const string RUNNING = 'running';
    public const string PAUSED = 'paused';
    public const string FINISHED = 'finished';
    public const string CANCELLED = 'cancelled';
    public const string FAILED = 'failed';

    public const array STATES = [self::WAITING_FOR_SIGN_IN, self::QUEUED, self::RUNNING, self::PAUSED, self::FINISHED, self::CANCELLED, self::FAILED];

    /** The states an import has not ended in: a mailbox has at most one import in them. */
    public const array LIVE = [self::WAITING_FOR_SIGN_IN, self::QUEUED, self::RUNNING, self::PAUSED];

    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public int $mailboxId,
        public string $mailboxPublicId,
        public string $source,
        public string $state,
        public ?string $stateReason,
        public ?string $signInUserCode,
        public ?string $signInUri,
        public ?string $signInExpiresAt,
        public ?string $sourceAccount,
        public bool $tokenHeld,
        public int $foldersTotal,
        public int $foldersDone,
        public int $messagesImported,
        public int $bytesImported,
        public int $errors,
        public ?string $lastError,
        public int $version,
        public string $createdAt,
        public string $createdByLabel,
        public string $updatedAt,
        public ?string $signedInAt,
        public ?string $endedAt,
        /** #1117: a Microsoft 365 import that reads the Online Archive too (a Microsoft preview), as its owner ticked. */
        public bool $includeArchive = false,
        /** #1117: how many of $messagesImported came from the Online Archive. */
        public int $archiveMessagesImported = 0,
        /** @var list<string> #1147 S4: what the import brings (ImportKinds), the mail always. */
        public array $brings = [ImportKinds::MAIL],
        /** @var array<string, array{imported: int, left_out: int, reasons?: array<string, int>, lost?: array<string, int>, skipped_calendars?: array<string, int>, skipped_folders?: array<string, int>}> #1147 S4: the counts of each kind besides the mail (ImportKinds::counts). */
        public array $kindCounts = [],
        /** #1855: the address of the shared mailbox a Microsoft 365 import reads; null the own mailbox of who signs in. */
        public ?string $sourceMailbox = null,
    ) {
    }

    /** Whether the import brings $kind (ImportKinds). */
    public function brings(string $kind): bool
    {
        return in_array($kind, $this->brings, true);
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row): self
    {
        $brings = ImportKinds::fromColumn($row['brings'] ?? null);
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (int) $row['mailbox_id'],
            (string) $row['mailbox_public_id'],
            (string) $row['source'],
            (string) $row['state'],
            $row['state_reason'] === null ? null : (string) $row['state_reason'],
            $row['sign_in_user_code'] === null ? null : (string) $row['sign_in_user_code'],
            $row['sign_in_uri'] === null ? null : (string) $row['sign_in_uri'],
            $row['sign_in_expires_at'] === null ? null : (string) $row['sign_in_expires_at'],
            $row['source_account'] === null ? null : (string) $row['source_account'],
            (bool) $row['token_held'],
            (int) $row['folders_total'],
            (int) $row['folders_done'],
            (int) $row['messages_imported'],
            (int) $row['bytes_imported'],
            (int) $row['errors'],
            $row['last_error'] === null ? null : (string) $row['last_error'],
            (int) $row['version'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
            $row['signed_in_at'] === null ? null : (string) $row['signed_in_at'],
            $row['ended_at'] === null ? null : (string) $row['ended_at'],
            (bool) ($row['include_archive'] ?? false),
            (int) ($row['archive_messages_imported'] ?? 0),
            $brings,
            ImportKinds::countsFromColumn($row['kind_counts'] ?? null, $brings),
            isset($row['source_mailbox']) ? (string) $row['source_mailbox'] : null,
        );
    }

    public function isLive(): bool
    {
        return in_array($this->state, self::LIVE, true);
    }

    /** @return array<string, mixed> */
    public function toApi(): array
    {
        $waiting = $this->state === self::WAITING_FOR_SIGN_IN && $this->signInUserCode !== null;
        $kinds = $this->kindCounts;
        foreach ($kinds as $kind => $counts) {
            foreach (ImportKinds::DETAILS[$kind] ?? [] as $detail) {
                $kinds[$kind][$detail] = (object) ($counts[$detail] ?? []); // {} when there are none, not []
            }
        }
        return [
            'id' => $this->publicId,
            'object' => 'mailbox_import',
            'mailbox_id' => $this->mailboxPublicId,
            'source' => $this->source,
            'state' => $this->state,
            'state_reason' => $this->stateReason,
            'sign_in' => $waiting ? [
                'user_code' => $this->signInUserCode,
                'verification_uri' => $this->signInUri,
                'expires_at' => Time::api($this->signInExpiresAt),
            ] : null,
            'source_account' => $this->sourceAccount,
            'source_mailbox' => $this->sourceMailbox,
            'include_archive' => $this->includeArchive,
            'brings' => $this->brings,
            'token_held' => $this->tokenHeld,
            'progress' => [
                'folders_total' => $this->foldersTotal,
                'folders_done' => $this->foldersDone,
                'messages' => $this->messagesImported,
                'archive_messages' => $this->archiveMessagesImported,
                'bytes' => $this->bytesImported,
                'errors' => $this->errors,
                'contacts' => $kinds[ImportKinds::CONTACTS] ?? null,
                'calendar' => $kinds[ImportKinds::CALENDAR] ?? null,
                'notes' => $kinds[ImportKinds::NOTES] ?? null,
            ],
            'last_error' => $this->lastError,
            'version' => $this->version,
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
            'signed_in_at' => Time::api($this->signedInAt),
            'ended_at' => Time::api($this->endedAt),
        ];
    }
}
