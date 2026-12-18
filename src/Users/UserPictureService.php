<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Users;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Time;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;

/**
 * A signed-in person's own profile picture (work item #737): upload, read and remove. Only the person changes it
 * (an operator viewing as them may not: Api::NOT_WHILE_VIEWING_AS); the viewing operator does see it. Uploads are
 * re-encoded by PictureImage before anything is stored.
 */
final class UserPictureService
{
    public function __construct(
        private readonly Connection $db,
        private readonly UserPictureRepository $pictures,
        private readonly AuditLog $audit,
    ) {
    }

    /** @return array<string, mixed>|null the picture's description, null when the person has none */
    public function describe(Actor $actor): ?array
    {
        $found = $this->pictures->find(Access::requireUser($actor));
        return $found === null ? null : self::toApi($found);
    }

    /** @return array{object: string, version: string, content_type: string, data: string} */
    public function image(Actor $actor): array
    {
        $found = $this->pictures->image(Access::requireUser($actor)) ?? throw Failure::notFound('picture');
        return ['object' => 'picture_image', 'version' => $found['version'], 'content_type' => $found['content_type'], 'data' => base64_encode($found['image'])];
    }

    /** @return array<string, mixed> the new picture's description */
    public function upload(Actor $actor, string $base64): array
    {
        $userId = Access::requireUser($actor);
        $bytes = base64_decode($base64, true);
        if ($bytes === false) {
            throw Failure::field('/image', 'picture_encoding', 'Send the picture as base64.');
        }
        $image = PictureImage::normalise($bytes);
        return $this->db->transaction(function () use ($actor, $userId, $image): array {
            $user = $this->db->row('SELECT public_id FROM users WHERE id = ? AND deleted_at IS NULL FOR UPDATE', [$userId]) ?? throw Failure::unauthenticated('Your account no longer exists.');
            $this->pictures->save($userId, $image, PictureImage::CONTENT_TYPE);
            $this->audit->record($actor, null, 'user.picture_updated', 'user', (string) $user['public_id'], ['bytes' => strlen($image)]);
            return self::toApi($this->pictures->find($userId) ?? throw new \LogicException('The picture just saved is gone.'));
        });
    }

    /** Removing a picture that is not there changes nothing: a second click is harmless. */
    public function remove(Actor $actor): void
    {
        $userId = Access::requireUser($actor);
        $this->db->transaction(function () use ($actor, $userId): void {
            if ($this->pictures->delete($userId)) {
                $publicId = (string) $this->db->value('SELECT public_id FROM users WHERE id = ?', [$userId]);
                $this->audit->record($actor, null, 'user.picture_removed', 'user', $publicId, []);
            }
        });
    }

    /**
     * @param array{version: string, content_type: string, bytes: int, updated_at: string} $found
     * @return array<string, mixed>
     */
    private static function toApi(array $found): array
    {
        return [
            'object' => 'picture',
            'version' => $found['version'],
            'content_type' => $found['content_type'],
            'width' => PictureImage::SIZE,
            'height' => PictureImage::SIZE,
            'bytes' => $found['bytes'],
            'updated_at' => Time::api($found['updated_at']),
        ];
    }
}
