<?php

declare(strict_types=1);

namespace Mailkern\Tenants;

use Mailkern\Kernel\Time;
use Mailkern\Retention\LitigationHold;
use Mailkern\Tenancy\SendingPolicy;

/** A customer account. */
final readonly class Tenant
{
    public const array STATUSES = ['active', 'suspended'];

    public function __construct(
        public int $id,
        public string $publicId,
        public string $name,
        public string $status,
        public int $version,
        public string $createdAt,
        public string $createdByLabel,
        public string $updatedAt,
        public ?string $deletedAt,
        public ?string $deletedByLabel,
        /** @var array{daily_messages?: ?int} the tenant's limits (slice 10); absent or null: no limit */
        public array $limits = [],
        /** The parent tenant (slice 12), its public id, status and deletion: null for a top-level tenant. */
        public ?int $parentTenantId = null,
        public ?string $parentPublicId = null,
        public ?string $parentStatus = null,
        public ?string $parentDeletedAt = null,
        /** @var array{message_bodies_days?: ?int, ledger_days?: ?int} the tenant's own retention (slice 13); null: not set */
        public array $retention = [],
        /** @var array{message_bodies_days?: ?int, ledger_days?: ?int} the parent's own retention, for a child */
        public array $parentRetention = [],
        /** @var array{bounce_days?: ?int, within_days?: ?int} the tenant's own soft bounce rule (#291); null: not set */
        public array $softBounces = [],
        /** @var array{bounce_days?: ?int, within_days?: ?int} the parent's own soft bounce rule, for a child */
        public array $parentSoftBounces = [],
        /** The litigation hold on every mailbox of the tenant (M8.3, #468): when it was placed (null: none), why, by whom. */
        public ?string $mailHoldAt = null,
        public ?string $mailHoldReason = null,
        public ?string $mailHoldByLabel = null,
        /** The level the hold was placed from (#969, LitigationHold::LEVEL_*); null: before #969, or no hold. */
        public ?int $mailHoldByLevel = null,
        /** The default quota of a new mailbox (#1550, decision Q3): copied at create when none is given; null: none. */
        public ?int $mailDefaultQuotaBytes = null,
        public ?int $mailDefaultQuotaMessages = null,
    ) {
    }

    /** The soft bounce rule's settings (#291): soft bounces on bounce_days different days within within_days. */
    public const array SOFT_BOUNCES = ['bounce_days' => null, 'within_days' => null];

    /**
     * Mailkern's default (#291, proposed in the pull request): an address that soft-bounced on 3 different UTC days
     * within 14 days, with no delivery to it in between, is suppressed. Counting days rather than bounces keeps a
     * burst (a full mailbox on one busy day) from suppressing an address that works again tomorrow.
     */
    public const array SOFT_BOUNCES_DEFAULTS = ['bounce_days' => 3, 'within_days' => 14];

    /**
     * The soft bounce rule that applies: each setting the tenant's own, else a child's parent's, else the default.
     * bounce_days never exceeds within_days (more days than the window holds could never be reached).
     *
     * @return array{bounce_days: int, within_days: int}
     */
    public function effectiveSoftBounces(): array
    {
        $within = $this->inherited('within_days', $this->softBounces, $this->parentSoftBounces, self::SOFT_BOUNCES_DEFAULTS);
        return ['bounce_days' => min($this->inherited('bounce_days', $this->softBounces, $this->parentSoftBounces, self::SOFT_BOUNCES_DEFAULTS), $within), 'within_days' => $within];
    }

    /**
     * One setting: the tenant's own, else for a child its parent's, else the default.
     *
     * @param array<string, mixed> $own @param array<string, mixed> $parent @param array<string, int> $defaults
     */
    private function inherited(string $name, array $own, array $parent, array $defaults): int
    {
        foreach ([$own[$name] ?? null, $this->isChild() ? ($parent[$name] ?? null) : null] as $value) {
            if (is_int($value) && $value > 0) {
                return $value;
            }
        }
        return $defaults[$name];
    }

    /**
     * The retention settings a tenant can have, each a number of days or null for "not set": message bodies and
     * the ledger (slice 13), audit events and daily usage counts (work item #345), the mail trace (#415), and how
     * long the mail server holds a quarantined message before it expires (M6.3, #453). The mailboxes' own mail (M8.3,
     * #468): how long a message stays in Trash and in Junk after it came into it, and how old any message may grow.
     */
    public const array RETENTION = ['message_bodies_days' => null, 'ledger_days' => null, 'audit_days' => null, 'usage_days' => null, 'trace_days' => null, 'quarantine_days' => null, 'mail_trash_days' => null, 'mail_junk_days' => null, 'mail_days' => null];

    /**
     * Mailkern's defaults when neither the tenant nor its parent sets one (docs/PLAN.md, decisions 10 and 11):
     * audit events and daily usage counts are kept 30 days by the owner's decision of 2026-12-04. mail_days 0: a
     * mailbox's mail outside Trash and Junk is kept for good unless the tenant says otherwise (docs/MAILSERVER.md,
     * section 2: mail is the user's data).
     */
    public const array RETENTION_DEFAULTS = ['message_bodies_days' => 3, 'ledger_days' => 30, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0];

    /** Audit events and usage counts are never purged inside 30 days, whatever a setting says (#345). */
    public const int RETENTION_FLOOR_DAYS = 30;

    /**
     * The retention that applies (slice 13, #345): each setting the tenant's own, else, for a child tenant, its
     * parent's, else Mailkern's default. A body is never kept longer than the ledger it belongs to; audit events
     * and usage counts never less than RETENTION_FLOOR_DAYS.
     *
     * @return array{message_bodies_days: int, ledger_days: int, audit_days: int, usage_days: int, trace_days: int, quarantine_days: int, mail_trash_days: int, mail_junk_days: int, mail_days: int}
     */
    public function effectiveRetention(): array
    {
        $ledger = $this->inherited('ledger_days', $this->retention, $this->parentRetention, self::RETENTION_DEFAULTS);
        return [
            'message_bodies_days' => min($this->inherited('message_bodies_days', $this->retention, $this->parentRetention, self::RETENTION_DEFAULTS), $ledger),
            'ledger_days' => $ledger,
            'audit_days' => max(self::RETENTION_FLOOR_DAYS, $this->inherited('audit_days', $this->retention, $this->parentRetention, self::RETENTION_DEFAULTS)),
            'usage_days' => max(self::RETENTION_FLOOR_DAYS, $this->inherited('usage_days', $this->retention, $this->parentRetention, self::RETENTION_DEFAULTS)),
            'trace_days' => max(self::RETENTION_FLOOR_DAYS, $this->inherited('trace_days', $this->retention, $this->parentRetention, self::RETENTION_DEFAULTS)),
            'quarantine_days' => $this->inherited('quarantine_days', $this->retention, $this->parentRetention, self::RETENTION_DEFAULTS),
            'mail_trash_days' => $this->inherited('mail_trash_days', $this->retention, $this->parentRetention, self::RETENTION_DEFAULTS),
            'mail_junk_days' => $this->inherited('mail_junk_days', $this->retention, $this->parentRetention, self::RETENTION_DEFAULTS),
            'mail_days' => $this->inherited('mail_days', $this->retention, $this->parentRetention, self::RETENTION_DEFAULTS),
        ];
    }

    /** A tenant with a parent. It has no children of its own: one level (docs/PLAN.md section 12). */
    public function isChild(): bool
    {
        return $this->parentTenantId !== null;
    }

    /** Whether the tenant is out of reach: deleted itself, or its parent is (children are deleted by inheritance). */
    public function isInactive(): bool
    {
        return $this->deletedAt !== null || $this->parentDeletedAt !== null;
    }

    /**
     * The limits a tenant can have, and their defaults: none (quarantine_bytes: the platform default, #1549).
     * mail_storage_bytes and mail_storage_messages (#1550): the cap on all the mail in the tenant's mailboxes.
     */
    public const array LIMITS = ['daily_messages' => null, 'quarantine_bytes' => null, 'mail_storage_bytes' => null, 'mail_storage_messages' => null];

    /** The limits that are kept when an update leaves them out (#1549, #1550), so an older form never wipes them. */
    public const array KEPT_LIMITS = ['quarantine_bytes', 'mail_storage_bytes', 'mail_storage_messages'];

    /**
     * The tenant's total storage cap (#1550, MAILSERVER.md section 2): bytes from 1 MiB to 1 PiB, messages from 1 to
     * 1,000,000,000. It may be lower than the sum of the mailboxes' quotas (decision Q4: overcommit).
     */
    public const int STORAGE_CAP_BYTES_MIN = 1_048_576;
    public const int STORAGE_CAP_BYTES_MAX = 1_125_899_906_842_624;
    public const int STORAGE_CAP_MESSAGES_MAX = 1_000_000_000;

    /** The tenant's cap on the bytes of mail in all its mailboxes (#1550); null for none. */
    public function storageCapBytes(): ?int
    {
        $cap = $this->limits['mail_storage_bytes'] ?? null;
        return is_int($cap) && $cap > 0 ? $cap : null;
    }

    /** The tenant's cap on the messages in all its mailboxes (#1550); null for none. */
    public function storageCapMessages(): ?int
    {
        $cap = $this->limits['mail_storage_messages'] ?? null;
        return is_int($cap) && $cap > 0 ? $cap : null;
    }

    /**
     * The quarantine's cap per tenant (#1549, MAILSERVER.md section 4): bytes of held copies, prefix included. Without
     * a value of its own a tenant gets the platform's, MAILSERVER_QUARANTINE_CAP_BYTES, else 1 GiB. A child has its own
     * cap and never shares its parent's. Only operators set it.
     */
    public const int QUARANTINE_CAP_DEFAULT = 1_073_741_824;
    public const int QUARANTINE_CAP_MIN = 1_048_576;
    public const int QUARANTINE_CAP_MAX = 1_099_511_627_776;

    /** The tenant's own quarantine cap in bytes (#1549); null when it has none and the platform default applies. */
    public function quarantineCapBytes(): ?int
    {
        $cap = $this->limits['quarantine_bytes'] ?? null;
        return is_int($cap) && $cap > 0 ? $cap : null;
    }

    /** Messages SES may accept for this tenant per UTC day; null for no limit. */
    public function dailyMessageLimit(): ?int
    {
        $limit = $this->limits['daily_messages'] ?? null;
        return is_int($limit) && $limit > 0 ? $limit : null;
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row): self
    {
        $limits = isset($row['limits']) && is_string($row['limits']) ? json_decode($row['limits'], true) : null;
        $retention = isset($row['retention']) && is_string($row['retention']) ? json_decode($row['retention'], true) : null;
        $parentRetention = isset($row['parent_retention']) && is_string($row['parent_retention']) ? json_decode($row['parent_retention'], true) : null;
        $softBounces = isset($row['soft_bounces']) && is_string($row['soft_bounces']) ? json_decode($row['soft_bounces'], true) : null;
        $parentSoftBounces = isset($row['parent_soft_bounces']) && is_string($row['parent_soft_bounces']) ? json_decode($row['parent_soft_bounces'], true) : null;
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (string) $row['name'],
            (string) $row['status'],
            (int) $row['version'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
            $row['deleted_at'] === null ? null : (string) $row['deleted_at'],
            $row['deleted_by_label'] === null ? null : (string) $row['deleted_by_label'],
            is_array($limits) ? array_intersect_key($limits, self::LIMITS) : [],
            isset($row['parent_tenant_id']) ? (int) $row['parent_tenant_id'] : null,
            isset($row['parent_public_id']) ? (string) $row['parent_public_id'] : null,
            isset($row['parent_status']) ? (string) $row['parent_status'] : null,
            isset($row['parent_deleted_at']) ? (string) $row['parent_deleted_at'] : null,
            is_array($retention) ? array_intersect_key($retention, self::RETENTION) : [],
            is_array($parentRetention) ? array_intersect_key($parentRetention, self::RETENTION) : [],
            is_array($softBounces) ? array_intersect_key($softBounces, self::SOFT_BOUNCES) : [],
            is_array($parentSoftBounces) ? array_intersect_key($parentSoftBounces, self::SOFT_BOUNCES) : [],
            isset($row['mail_hold_at']) ? (string) $row['mail_hold_at'] : null,
            isset($row['mail_hold_reason']) ? (string) $row['mail_hold_reason'] : null,
            isset($row['mail_hold_by_label']) ? (string) $row['mail_hold_by_label'] : null,
            isset($row['mail_hold_by_level']) ? (int) $row['mail_hold_by_level'] : null,
            isset($row['mail_default_quota_bytes']) ? (int) $row['mail_default_quota_bytes'] : null,
            isset($row['mail_default_quota_messages']) ? (int) $row['mail_default_quota_messages'] : null,
        );
    }

    /** Whether every mailbox of the tenant is on litigation hold (M8.3). */
    public function onHold(): bool
    {
        return $this->mailHoldAt !== null;
    }

    public function isDeleted(): bool
    {
        return $this->deletedAt !== null;
    }

    /**
     * A litigation hold as the API shows it (M8.3), a tenant's or a mailbox's.
     *
     * placed_from (#969): the level whoever placed it acted from, "tenant", "managing_tenant" or "operator"; only
     * someone above it, or a platform operator, may lift it.
     *
     * @return array{on: bool, since: ?string, reason: ?string, by: ?string, placed_from: ?string}
     */
    public static function hold(?string $at, ?string $reason, ?string $by, ?int $level = null): array
    {
        return ['on' => $at !== null, 'since' => Time::api($at), 'reason' => $at === null ? null : $reason, 'by' => $at === null ? null : $by,
            'placed_from' => $at === null ? null : LitigationHold::LEVEL_NAMES[$level ?? LitigationHold::LEVEL_TENANT] ?? 'tenant'];
    }

    private static function days(mixed $value): ?int
    {
        return is_int($value) && $value > 0 ? $value : null;
    }

    /**
     * @param bool $showParent whether the reader may see the hierarchy: operators and the parent do; a child's own
     *        key and members do not (it reads null, as a top-level tenant's does)
     * @return array<string, mixed>
     */
    public function toApi(bool $showParent = false): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'tenant',
            'parent_tenant_id' => $showParent ? $this->parentPublicId : null,
            'name' => $this->name,
            'status' => $this->status,
            'limits' => ['daily_messages' => $this->dailyMessageLimit(), 'quarantine_bytes' => $this->quarantineCapBytes(),
                'mail_storage_bytes' => $this->storageCapBytes(), 'mail_storage_messages' => $this->storageCapMessages()],
            // #1550: what a new mailbox gets when it is created without a quota; null: none
            'mail_default_quota' => ['bytes' => $this->mailDefaultQuotaBytes, 'messages' => $this->mailDefaultQuotaMessages],
            // Slice 13: the tenant's own settings (null: not set) and what applies. What applies may come from a
            // parent; only the number is shown, never where it came from.
            'retention' => [
                'message_bodies_days' => self::days($this->retention['message_bodies_days'] ?? null),
                'ledger_days' => self::days($this->retention['ledger_days'] ?? null),
                'audit_days' => self::days($this->retention['audit_days'] ?? null),
                'usage_days' => self::days($this->retention['usage_days'] ?? null),
                'trace_days' => self::days($this->retention['trace_days'] ?? null),
                'quarantine_days' => self::days($this->retention['quarantine_days'] ?? null),
                'mail_trash_days' => self::days($this->retention['mail_trash_days'] ?? null),
                'mail_junk_days' => self::days($this->retention['mail_junk_days'] ?? null),
                'mail_days' => self::days($this->retention['mail_days'] ?? null),
            ],
            'retention_effective' => $this->effectiveRetention(),
            // M8.3: the litigation hold on every mailbox of the tenant
            'litigation_hold' => self::hold($this->mailHoldAt, $this->mailHoldReason, $this->mailHoldByLabel, $this->mailHoldByLevel),
            // #291: the soft bounce rule, the same way.
            'soft_bounces' => [
                'bounce_days' => self::days($this->softBounces['bounce_days'] ?? null),
                'within_days' => self::days($this->softBounces['within_days'] ?? null),
            ],
            'soft_bounces_effective' => $this->effectiveSoftBounces(),
            'sending' => SendingPolicy::for($this)->toApi(),
            'version' => $this->version,
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
            'deleted_at' => Time::api($this->deletedAt),
            'deleted_by' => $this->deletedByLabel,
        ];
    }
}
