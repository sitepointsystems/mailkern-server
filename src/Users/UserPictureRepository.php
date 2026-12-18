<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Users;

use Mailkern\Db\Connection;

/** The user_avatars table (work item #737): at most one re-encoded profile picture per person. */
final class UserPictureRepository
{
    /**
     * The people an erase of the tenant leaves without any tenant: members of it (removed memberships included)
     * who are not operators and have no live membership anywhere else. Their pictures go with the tenant; someone
     * who still belongs to another tenant keeps theirs.
     */
    private const string LEFT_WITHOUT_TENANT = 'SELECT a.user_id FROM user_avatars a JOIN users u ON u.id = a.user_id'
        . ' WHERE u.is_operator = 0'
        . ' AND EXISTS (SELECT 1 FROM memberships m WHERE m.user_id = a.user_id AND m.tenant_id = ?)'
        . ' AND NOT EXISTS (SELECT 1 FROM memberships o WHERE o.user_id = a.user_id AND o.tenant_id <> ? AND o.deleted_at IS NULL)';

    public function __construct(private readonly Connection $db)
    {
    }

    /**
     * What the header needs on every page, without the image itself.
     *
     * @return array{version: string, content_type: string, bytes: int, updated_at: string}|null
     */
    public function find(int $userId): ?array
    {
        $row = $this->db->row('SELECT version, content_type, bytes, updated_at FROM user_avatars WHERE user_id = ?', [$userId]);
        return $row === null ? null : ['version' => (string) $row['version'], 'content_type' => (string) $row['content_type'], 'bytes' => (int) $row['bytes'], 'updated_at' => (string) $row['updated_at']];
    }

    /** @return array{version: string, content_type: string, image: string}|null */
    public function image(int $userId): ?array
    {
        $row = $this->db->row('SELECT version, content_type, image FROM user_avatars WHERE user_id = ?', [$userId]);
        return $row === null ? null : ['version' => (string) $row['version'], 'content_type' => (string) $row['content_type'], 'image' => (string) $row['image']];
    }

    /** Stores the picture, replacing any earlier one, under a new random version. */
    public function save(int $userId, string $image, string $contentType): string
    {
        $version = bin2hex(random_bytes(8));
        $now = $this->db->now();
        $this->db->execute(
            'INSERT INTO user_avatars (user_id, version, content_type, bytes, image, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)'
            . ' ON DUPLICATE KEY UPDATE version = VALUES(version), content_type = VALUES(content_type), bytes = VALUES(bytes), image = VALUES(image), updated_at = VALUES(updated_at)',
            [$userId, $version, $contentType, strlen($image), $image, $now, $now],
        );
        return $version;
    }

    public function delete(int $userId): bool
    {
        return $this->db->execute('DELETE FROM user_avatars WHERE user_id = ?', [$userId]) > 0;
    }

    public function countForUser(int $userId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM user_avatars WHERE user_id = ?', [$userId]);
    }

    /** The pictures an erase of the tenant takes along (LEFT_WITHOUT_TENANT). */
    public function countLeftByTenantErase(int $tenantId): int
    {
        return count($this->db->column(self::LEFT_WITHOUT_TENANT, [$tenantId, $tenantId]));
    }

    /** Deletes those pictures; run in the erase's transaction, before the memberships go. */
    public function deleteLeftByTenantErase(int $tenantId): int
    {
        $ids = array_map('intval', $this->db->column(self::LEFT_WITHOUT_TENANT, [$tenantId, $tenantId]));
        if ($ids === []) {
            return 0;
        }
        return $this->db->execute('DELETE FROM user_avatars WHERE user_id IN (' . implode(',', array_fill(0, count($ids), '?')) . ')', $ids);
    }
}
