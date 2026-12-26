<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ai;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Time;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\TenantRepository;

/**
 * A mailbox user's own AI assist setting (work item #1467, plan #1433 S3, decisions 11 and 12), kept on the server so it
 * holds on every device and over every door:
 * - enabled, the user's off switch: on by default, on the tenant's own key and on the platform's (#1880). Off means
 *   no AI for the mailbox: AssistService refuses with ai_not_available.
 * - notice_seen_at, when the user read the plain statement and chose "Continue". Until then AssistService sends nothing
 *   (notice_required). It is set once, and taken back only when the tenant moves from its own key
 *   to the platform's (#1884, TenantAiService::showStatementAgain): the statement they read was of the tenant's.
 * - language, the target language of Translate the user last chose (a BCP 47 tag), or null for the browser's.
 *
 * Only the mailbox's own user changes it, over JMAP (AiSettings/set through the internal API). The tenant's people see
 * it on the mailbox's page (mailbox_ai.get, mailboxes:read) and in the audit, but cannot change it: it is the user's
 * choice. A change of the switch or the notice is audited; the language is not (it says nothing about what is sent).
 */
final class MailboxAiService
{
    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
    ) {
    }

    /** @return array{enabled: bool, notice_seen_at: ?string, language: ?string, updated_at: ?string} the setting, in the database's time */
    public function forMailbox(int $mailboxId): array
    {
        $row = $this->db->row('SELECT enabled, notice_seen_at, language, updated_at FROM mailbox_ai_settings WHERE mailbox_id = ?', [$mailboxId]);
        return [
            'enabled' => $row === null || (bool) $row['enabled'],
            'notice_seen_at' => self::text($row['notice_seen_at'] ?? null),
            'language' => self::text($row['language'] ?? null),
            'updated_at' => self::text($row['updated_at'] ?? null),
        ];
    }

    /**
     * The setting as the /v1 API shows it to the tenant's people (mailbox_ai.get): the user's switch, whether they saw
     * the statement, their language, and whether the tenant has AI assist at all, on its own key or the platform's (AiSource).
     *
     * @return array<string, mixed>
     */
    public function get(Actor $actor, string $tenantPublicId, string $mailboxPublicId): array
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, Scope::MAILBOXES_READ, $tenant->id);
        $id = $this->db->value('SELECT id FROM mailboxes WHERE public_id = ? AND tenant_id = ?', [$mailboxPublicId, $tenant->id]);
        if ($id === null) {
            throw Failure::notFound('mailbox');
        }
        $s = $this->forMailbox((int) $id);
        return [
            'object' => 'mailbox_ai',
            'mailbox_id' => $mailboxPublicId,
            'tenant_ai_available' => AiSource::forTenant($this->db, $tenant->id)->on(),
            'enabled' => $s['enabled'],
            'notice_seen_at' => Time::api($s['notice_seen_at']),
            'language' => $s['language'],
            'updated_at' => Time::api($s['updated_at']),
        ];
    }

    /**
     * The mailbox's own user changes the setting (AiSettings/set over JMAP). $input may hold enabled (a boolean),
     * notice_seen (true: the user chose "Continue" now; it is kept once) and language (a BCP 47
     * tag, or null for the browser's). What is the same as before changes nothing.
     *
     * @param array<string, mixed> $input
     * @return array{enabled: bool, notice_seen_at: ?string, language: ?string, updated_at: ?string}
     */
    public function set(Actor $mailbox, array $input): array
    {
        if (!$mailbox->isMailbox() || $mailbox->tenantId === null || $mailbox->tenantPublicId === null) {
            throw new \InvalidArgumentException('Only a mailbox changes its own AI assist setting.');
        }
        $errors = [];
        foreach (array_keys($input) as $field) {
            if (!in_array($field, ['enabled', 'notice_seen', 'language'], true)) {
                $errors[] = ['pointer' => '/' . $field, 'code' => 'unknown', 'message' => 'This field is not part of the setting.'];
            }
        }
        if (array_key_exists('enabled', $input) && !is_bool($input['enabled'])) {
            $errors[] = ['pointer' => '/enabled', 'code' => 'type', 'message' => 'enabled is true or false.'];
        }
        if (array_key_exists('notice_seen', $input) && $input['notice_seen'] !== true) {
            $errors[] = ['pointer' => '/notice_seen', 'code' => 'enum', 'message' => 'notice_seen is only ever set to true: the statement was read.'];
        }
        if (array_key_exists('language', $input) && $input['language'] !== null
            && (!is_string($input['language']) || preg_match(AssistPrompts::LANGUAGE, $input['language']) !== 1)) {
            $errors[] = ['pointer' => '/language', 'code' => 'format', 'message' => 'The language is a BCP 47 tag, such as en, de or pt-BR, or null.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        return $this->db->transaction(function () use ($mailbox, $input): array {
            $this->db->execute('INSERT IGNORE INTO mailbox_ai_settings (mailbox_id, tenant_id, enabled, updated_at) VALUES (?, ?, 1, ?)', [$mailbox->id, $mailbox->tenantId, $this->db->now()]);
            $row = $this->db->row('SELECT enabled, notice_seen_at, language FROM mailbox_ai_settings WHERE mailbox_id = ? FOR UPDATE', [$mailbox->id]);
            \assert($row !== null);
            $was = ['enabled' => (bool) $row['enabled'], 'notice_seen_at' => self::text($row['notice_seen_at']), 'language' => self::text($row['language'])];
            $now = $was;
            if (array_key_exists('enabled', $input)) {
                $now['enabled'] = (bool) $input['enabled'];
            }
            if (($input['notice_seen'] ?? false) === true && $was['notice_seen_at'] === null) {
                $now['notice_seen_at'] = $this->db->now();
            }
            if (array_key_exists('language', $input)) {
                $now['language'] = is_string($input['language']) ? $input['language'] : null;
            }
            if ($now !== $was) {
                $this->db->execute(
                    'UPDATE mailbox_ai_settings SET enabled = ?, notice_seen_at = ?, language = ?, updated_at = ? WHERE mailbox_id = ?',
                    [$now['enabled'] ? 1 : 0, $now['notice_seen_at'], $now['language'], $this->db->now(), $mailbox->id],
                );
            }
            if ($now['enabled'] !== $was['enabled']) {
                $this->audit->record($mailbox, $mailbox->tenantId, $now['enabled'] ? 'ai.mailbox_enabled' : 'ai.mailbox_disabled', 'mailbox', $mailbox->publicId, ['enabled' => $now['enabled']]);
            }
            if ($now['notice_seen_at'] !== $was['notice_seen_at']) {
                $this->audit->record($mailbox, $mailbox->tenantId, 'ai.mailbox_notice_seen', 'mailbox', $mailbox->publicId, []);
            }
            return $this->forMailbox($mailbox->id);
        });
    }

    private static function text(mixed $v): ?string
    {
        return is_string($v) && $v !== '' ? $v : null;
    }
}
