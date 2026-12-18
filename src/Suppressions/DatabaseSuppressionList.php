<?php

declare(strict_types=1);

namespace Mailkern\Suppressions;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Shared\Crypto\LookupHasher;
use Mailkern\Tenancy\Actor;

/**
 * SuppressionList on the suppressions table. Audit events name the suppression and its reason, never the
 * address, so erasing a suppression leaves no copy of the address behind.
 */
final class DatabaseSuppressionList implements SuppressionList
{
    public function __construct(
        private readonly Connection $db,
        private readonly SuppressionRepository $suppressions,
        private readonly LookupHasher $hasher,
        private readonly AuditLog $audit,
    ) {
    }

    public function hashOf(string $email): ?string
    {
        $canonical = SuppressionRules::canonicalEmail($email);
        return $canonical === null ? null : $this->hasher->email($canonical);
    }

    public function activeReasons(int $tenantId, string $emailHash): array
    {
        return $this->suppressions->activeReasons($tenantId, $emailHash);
    }

    public function add(int $tenantId, string $email, string $reason, string $source, Actor $actor, string $note = ''): SuppressionAdded
    {
        $canonical = SuppressionRules::canonicalEmail($email) ?? throw new \InvalidArgumentException('Not an e-mail address.');
        if (!in_array($reason, Suppression::REASONS, true)) {
            throw new \InvalidArgumentException("Unknown suppression reason: $reason");
        }
        if (!in_array($source, Suppression::SOURCES, true)) {
            throw new \InvalidArgumentException("Unknown suppression source: $source");
        }
        $note = mb_substr(trim(preg_replace('/[\x00-\x1F\x7F]+/u', ' ', $note) ?? ''), 0, SuppressionRules::NOTE_MAX);
        $hash = $this->hasher->email($canonical);
        return $this->db->transaction(function () use ($tenantId, $canonical, $hash, $reason, $source, $note, $actor): SuppressionAdded {
            // Two attempts: when another request suppresses the address between the read and the insert,
            // the second round finds its row.
            for ($attempt = 0; $attempt < 2; $attempt++) {
                $live = $this->suppressions->liveByHash($tenantId, $hash, lock: true);
                if ($live === null) {
                    $added = $this->suppressions->addUnlessLive($tenantId, $canonical, $hash, $reason, $source, $note, $actor);
                    if ($added === null) {
                        continue;
                    }
                    $this->audit->record($actor, $tenantId, 'suppression.created', 'suppression', $added->publicId, ['reason' => $reason, 'source' => $source]);
                    return new SuppressionAdded($added, SuppressionAdded::ADDED);
                }
                if (!Suppression::stronger($reason, $live->reason)) {
                    return new SuppressionAdded($live, SuppressionAdded::UNCHANGED);
                }
                $this->suppressions->update($live->id, $live->version, ['reason' => $reason]) || throw new \RuntimeException('The suppression changed while it was strengthened.');
                $this->audit->record($actor, $tenantId, 'suppression.updated', 'suppression', $live->publicId, ['reason' => ['from' => $live->reason, 'to' => $reason], 'source' => $source]);
                return new SuppressionAdded($this->suppressions->byId($live->id) ?? $live, SuppressionAdded::STRENGTHENED);
            }
            throw new \RuntimeException('The address could not be suppressed: it kept changing.');
        });
    }
}
