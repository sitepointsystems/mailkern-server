<?php

declare(strict_types=1);

namespace Mailkern\Deletion;

use Mailkern\Kernel\Failure;

/** Hard delete is reachable only from the soft-deleted state (docs/PLAN.md section 4). */
final class NotDeleted
{
    public static function refuse(bool $isDeleted, string $what): void
    {
        if (!$isDeleted) {
            throw Failure::conflict('not_deleted', "Delete the $what first; only a deleted $what can be deleted permanently.");
        }
    }
}
