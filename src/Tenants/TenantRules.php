<?php

declare(strict_types=1);

namespace Mailkern\Tenants;

use Mailkern\Kernel\Fields;
use Mailkern\Retention\LitigationHold;

/**
 * Validation of tenant input: name 1 to 120 characters, status active or suspended, and limits (slice 10):
 * an object with daily_messages, a whole number from 1 to 10,000,000 or null for no limit, and quarantine_bytes
 * (#1549), 1 MiB to 1 TiB or null for the platform default (only operators set it: TenantService), and the mail
 * storage cap (#1550), mail_storage_bytes (1 MiB to 1 PiB) and mail_storage_messages (1 to 1,000,000,000). Limits are
 * stored as JSON, with the cleaned value of every known limit. Retention (slice 13) and the soft bounce rule
 * (#291) the same way.
 */
final class TenantRules
{
    public const int MAX_DAILY_MESSAGES = 10_000_000;
    /** A mailbox's quota at most (MailServer\MailDirectory::MAX_QUOTA_*), and so the tenant's default quota (#1550). */
    public const int MAX_QUOTA_BYTES = 1_099_511_627_776;
    public const int MAX_QUOTA_MESSAGES = 10_000_000;
    /** The longest retention a tenant may set, in days (slice 13). */
    public const array MAX_RETENTION_DAYS = ['message_bodies_days' => 365, 'ledger_days' => 3650, 'audit_days' => 3650, 'usage_days' => 3650, 'trace_days' => 3650, 'quarantine_days' => 365, 'mail_trash_days' => 3650, 'mail_junk_days' => 3650, 'mail_days' => 36500];
    /**
     * The soft bounce rule's ranges (#291): at least 2 days with a soft bounce (one is a bad day, not a dead
     * mailbox), at most 30; a window of 2 to 90 days.
     */
    public const array SOFT_BOUNCE_RANGES = ['bounce_days' => [2, 30], 'within_days' => [2, 90]];

    /**
     * @param array<string, mixed> $input
     * @return array{name: string, status?: string, limits?: string, retention?: string, soft_bounces?: string}
     */
    public static function forCreate(array $input): array
    {
        $fields = (new Fields($input))
            ->only(['name', 'status', 'limits', 'retention', 'soft_bounces'])
            ->text('name', 'Name', 1, 120, true)
            ->enum('status', 'Status', Tenant::STATUSES, false);
        self::limits($fields, $input);
        self::retention($fields, $input);
        self::softBounces($fields, $input);
        /** @var array{name: string, status?: string, limits?: string, retention?: string, soft_bounces?: string} */
        return $fields->done();
    }

    /**
     * @param array<string, mixed> $input
     * @return array{name?: string, status?: string, limits?: string, retention?: string, soft_bounces?: string, litigation_hold?: array{on: bool, reason: ?string}}
     */
    public static function forUpdate(array $input): array
    {
        $fields = (new Fields($input))
            ->only(['name', 'status', 'limits', 'retention', 'soft_bounces', 'litigation_hold'])
            ->text('name', 'Name', 1, 120, false)
            ->enum('status', 'Status', Tenant::STATUSES, false);
        self::limits($fields, $input);
        self::retention($fields, $input);
        self::softBounces($fields, $input);
        LitigationHold::rules($fields, $input); // M8.3: every mailbox of the tenant
        /** @var array{name?: string, status?: string, limits?: string, retention?: string, soft_bounces?: string, litigation_hold?: array{on: bool, reason: ?string}} */
        return $fields->done();
    }

    /**
     * The tenant's default mailbox quota (#1550): {"quota": {"bytes": ?int, "messages": ?int}}, each in the range a
     * mailbox's own quota has; null or 0 for no default. A key left out is kept.
     *
     * @param array<string, mixed> $input
     * @return array{mail_default_quota_bytes?: ?int, mail_default_quota_messages?: ?int}
     */
    public static function forMailDefaults(array $input): array
    {
        $fields = (new Fields($input))->only(['quota']);
        $quota = $input['quota'] ?? null;
        if (!is_array($quota) || ($quota !== [] && array_is_list($quota))) {
            $fields->error('quota', 'type', 'Send quota as an object with bytes and messages, for example {"quota": {"bytes": 10737418240}}.');
            /** @var array{} */
            return $fields->done();
        }
        foreach (['bytes' => [self::MAX_QUOTA_BYTES, 'The default quota in bytes can be at most 1 TiB (1,099,511,627,776 bytes); leave it empty for none.'],
            'messages' => [self::MAX_QUOTA_MESSAGES, 'The default quota in messages can be at most 10,000,000; leave it empty for none.']] as $key => [$max, $message]) {
            if (!array_key_exists($key, $quota)) {
                continue;
            }
            $value = $quota[$key];
            if ($value === null || $value === 0) {
                $fields->accept('mail_default_quota_' . $key, null);
            } elseif (!is_int($value) || $value < 0 || $value > $max) {
                $fields->error('quota/' . $key, 'out_of_range', $message);
            } else {
                $fields->accept('mail_default_quota_' . $key, $value);
            }
        }
        foreach (array_keys($quota) as $key) {
            if ($key !== 'bytes' && $key !== 'messages') {
                $fields->error('quota/' . $key, 'unknown_field', "There is no field \"$key\" in quota.");
            }
        }
        /** @var array{mail_default_quota_bytes?: ?int, mail_default_quota_messages?: ?int} */
        return $fields->done();
    }

    /** @param array<string, mixed> $input */
    private static function limits(Fields $fields, array $input): void
    {
        if (!array_key_exists('limits', $input)) {
            return;
        }
        $limits = $input['limits'];
        if (!is_array($limits) || ($limits !== [] && array_is_list($limits))) {
            $fields->error('limits', 'type', 'Limits must be an object, for example {"daily_messages": 1000}.');
            return;
        }
        $clean = Tenant::LIMITS;
        $ok = true;
        foreach ($limits as $name => $value) {
            if (!array_key_exists((string) $name, Tenant::LIMITS)) {
                $fields->error("limits/$name", 'unknown_field', "There is no limit \"$name\".");
                $ok = false;
                continue;
            }
            if ($name === 'quarantine_bytes') {
                // #1549: the quarantine's cap, 1 MiB to 1 TiB; empty for the platform default
                if ($value !== null && (!is_int($value) || $value < Tenant::QUARANTINE_CAP_MIN || $value > Tenant::QUARANTINE_CAP_MAX)) {
                    $fields->error("limits/$name", 'range', 'The quarantine cap must be a whole number of bytes from ' . number_format(Tenant::QUARANTINE_CAP_MIN) . ' (1 MiB) to ' . number_format(Tenant::QUARANTINE_CAP_MAX) . ' (1 TiB), or empty for the platform default.');
                    $ok = false;
                    continue;
                }
            } elseif ($name === 'mail_storage_bytes') {
                // #1550: the cap on all the mail in the tenant's mailboxes, 1 MiB to 1 PiB; empty for none
                if ($value !== null && (!is_int($value) || $value < Tenant::STORAGE_CAP_BYTES_MIN || $value > Tenant::STORAGE_CAP_BYTES_MAX)) {
                    $fields->error("limits/$name", 'range', 'The mail storage cap must be a whole number of bytes from ' . number_format(Tenant::STORAGE_CAP_BYTES_MIN) . ' (1 MiB) to ' . number_format(Tenant::STORAGE_CAP_BYTES_MAX) . ' (1 PiB), or empty for no cap.');
                    $ok = false;
                    continue;
                }
            } elseif ($name === 'mail_storage_messages') {
                if ($value !== null && (!is_int($value) || $value < 1 || $value > Tenant::STORAGE_CAP_MESSAGES_MAX)) {
                    $fields->error("limits/$name", 'range', 'The cap on stored messages must be a whole number from 1 to ' . number_format(Tenant::STORAGE_CAP_MESSAGES_MAX) . ', or empty for no cap.');
                    $ok = false;
                    continue;
                }
            } elseif ($value !== null && (!is_int($value) || $value < 1 || $value > self::MAX_DAILY_MESSAGES)) {
                $fields->error("limits/$name", 'range', 'The daily message limit must be a whole number from 1 to ' . number_format(self::MAX_DAILY_MESSAGES) . ', or empty for no limit.');
                $ok = false;
                continue;
            }
            $clean[(string) $name] = $value;
        }
        if ($ok) {
            $fields->accept('limits', json_encode($clean, JSON_THROW_ON_ERROR));
        }
    }

    /**
     * Retention (slice 13, #345): an object with message_bodies_days (1 to 365), ledger_days (1 to 3,650),
     * audit_days, usage_days and trace_days (30 to 3,650: never less than 30 days), quarantine_days (1 to 365, M6.3),
     * mail_trash_days and mail_junk_days (1 to 3,650) and mail_days (1 to 36,500; M8.3), each null for "not set". Sent on update,
     * it replaces the tenant's retention. A body cannot be kept longer than its ledger.
     *
     * @param array<string, mixed> $input
     */
    private static function retention(Fields $fields, array $input): void
    {
        self::days($fields, $input, 'retention', 'Retention must be an object, for example {"message_bodies_days": 3, "ledger_days": 30}.', 'retention setting', [
            'message_bodies_days' => ['Message bodies', 1, self::MAX_RETENTION_DAYS['message_bodies_days']],
            'ledger_days' => ['The ledger', 1, self::MAX_RETENTION_DAYS['ledger_days']],
            'audit_days' => ['Audit events', Tenant::RETENTION_FLOOR_DAYS, self::MAX_RETENTION_DAYS['audit_days']],
            'usage_days' => ['Daily usage counts', Tenant::RETENTION_FLOOR_DAYS, self::MAX_RETENTION_DAYS['usage_days']],
            'trace_days' => ['The mail trace', Tenant::RETENTION_FLOOR_DAYS, self::MAX_RETENTION_DAYS['trace_days']],
            'quarantine_days' => ['Held messages', 1, self::MAX_RETENTION_DAYS['quarantine_days']],
            'mail_trash_days' => ['Mail in Trash', 1, self::MAX_RETENTION_DAYS['mail_trash_days']],
            'mail_junk_days' => ['Mail in Junk', 1, self::MAX_RETENTION_DAYS['mail_junk_days']],
            'mail_days' => ['Any mail', 1, self::MAX_RETENTION_DAYS['mail_days']],
        ],['message_bodies_days', 'ledger_days', 'Message bodies cannot be kept longer than the ledger they belong to.']);
    }

    /**
     * The soft bounce rule (#291): an object with bounce_days (2 to 30) and within_days (2 to 90), each null for
     * "not set". An address is suppressed once it soft-bounced on bounce_days different days within within_days
     * with no delivery in between. Sent on update, it replaces the tenant's rule.
     *
     * @param array<string, mixed> $input
     */
    private static function softBounces(Fields $fields, array $input): void
    {
        self::days($fields, $input, 'soft_bounces', 'The soft bounce rule must be an object, for example {"bounce_days": 3, "within_days": 14}.', 'soft bounce setting', [
            'bounce_days' => ['Days with a soft bounce', self::SOFT_BOUNCE_RANGES['bounce_days'][0], self::SOFT_BOUNCE_RANGES['bounce_days'][1]],
            'within_days' => ['The window', self::SOFT_BOUNCE_RANGES['within_days'][0], self::SOFT_BOUNCE_RANGES['within_days'][1]],
        ], ['bounce_days', 'within_days', 'There cannot be more days with a soft bounce than days in the window.']);
    }

    /**
     * An object of day counts stored as JSON with every known setting: each null ("not set") or a whole number in
     * its range; $notAbove says one setting may not exceed another when both are given.
     *
     * @param array<string, mixed> $input
     * @param array<string, array{0: string, 1: int, 2: int}> $settings name => label, min, max
     * @param array{0: string, 1: string, 2: string} $notAbove the setting, the one it may not exceed, the message
     */
    private static function days(Fields $fields, array $input, string $key, string $typeMessage, string $what, array $settings, array $notAbove): void
    {
        if (!array_key_exists($key, $input)) {
            return;
        }
        $given = $input[$key];
        if (!is_array($given) || ($given !== [] && array_is_list($given))) {
            $fields->error($key, 'type', $typeMessage);
            return;
        }
        $clean = array_fill_keys(array_keys($settings), null);
        $ok = true;
        foreach ($given as $name => $value) {
            $name = (string) $name;
            if (!isset($settings[$name])) {
                $fields->error("$key/$name", 'unknown_field', "There is no $what \"$name\".");
                $ok = false;
                continue;
            }
            [$label, $min, $max] = $settings[$name];
            if ($value !== null && (!is_int($value) || $value < $min || $value > $max)) {
                $fields->error("$key/$name", 'range', "$label: a whole number of days from $min to " . number_format($max) . ', or empty for the default.');
                $ok = false;
                continue;
            }
            $clean[$name] = $value;
        }
        [$lower, $upper, $message] = $notAbove;
        if ($ok && $clean[$lower] !== null && $clean[$upper] !== null && $clean[$lower] > $clean[$upper]) {
            $fields->error("$key/$lower", 'range', $message);
            $ok = false;
        }
        if ($ok) {
            $fields->accept($key, json_encode($clean, JSON_THROW_ON_ERROR));
        }
    }
}
