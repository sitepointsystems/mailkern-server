<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Time;

/**
 * A tenant's spam policy (M1.11 part 2; docs/MAILSERVER.md section 4): the score from which each outcome applies,
 * in tenths of a point, or null for an outcome the tenant turned off. Those that are on rise from tag to quarantine
 * to reject, each from 0.1 to 999.9 points, so GTUBE (1000 points) always reaches the strictest outcome that is on.
 * The same rule as mk-mail's spam.Thresholds.Validate, which checks the answer again.
 */
final readonly class SpamPolicy
{
    public const array OUTCOMES = ['tag', 'quarantine', 'reject'];
    /** The defaults, in tenths: 5, 10 and 15 points. */
    public const array DEFAULTS = ['tag' => 50, 'quarantine' => 100, 'reject' => 150];
    public const int MIN = 1;
    public const int MAX = 9999;

    public function __construct(
        public ?int $tag,
        public ?int $quarantine,
        public ?int $reject,
        /** Whether this is the tenant's own choice (a row) or the defaults. */
        public bool $custom = false,
        public int $version = 0,
        public ?string $updatedAt = null,
        public ?string $updatedBy = null,
        /** Whether the tenant sends DMARC aggregate reports (M5.6, DmarcReportService); off by default. */
        public bool $dmarcReports = false,
        /** How often each mailbox gets a digest of its held messages (M6.4, QuarantineDigestService); off by default. */
        public string $quarantineDigest = 'off',
        /** The virus policy (docs/VIRUS-SCANNING.md section 3): a value of VIRUS for each of its keys. */
        public string $virusScan = self::VIRUS_DEFAULTS['virus_scan'],
        public string $virusAction = self::VIRUS_DEFAULTS['virus_action'],
        public string $virusUnscanned = self::VIRUS_DEFAULTS['virus_unscanned'],
        public string $virusOutbound = self::VIRUS_DEFAULTS['virus_outbound'],
        /** The text put in front of the Subject of a copy whose verdict is tag (#1555), such as [SPAM]; null is off. */
        public ?string $subjectTag = null,
    ) {
    }

    /** A subject tag (#1555): 1 to 32 printable ASCII characters, without a space at either end; mk-mail checks it again. */
    public const string SUBJECT_TAG = '/^[\x21-\x7e](?:[\x20-\x7e]{0,30}[\x21-\x7e])?$/';

    /** Whether $tag is a subject tag the policy may hold. */
    public static function validSubjectTag(mixed $tag): bool
    {
        return is_string($tag) && preg_match(self::SUBJECT_TAG, $tag) === 1;
    }

    /** The virus policy's settings and what each may be. */
    public const array VIRUS = [
        'virus_scan' => ['on', 'off'],
        'virus_action' => ['reject', 'quarantine'],
        'virus_unscanned' => ['defer', 'accept'],
        'virus_outbound' => ['on', 'off'],
    ];
    /** Their defaults (D15 to D18), the same as mk-mail's scan.DefaultPolicy and as the columns'. */
    public const array VIRUS_DEFAULTS = ['virus_scan' => 'on', 'virus_action' => 'reject', 'virus_unscanned' => 'defer', 'virus_outbound' => 'on'];
    /** Every field an update may give, as the messages name them. */
    public const string FIELDS = 'tag, quarantine, reject, subject_tag, dmarc_reports, quarantine_digest, virus_scan, virus_action, virus_unscanned and virus_outbound';

    /** The digest's frequencies (M6.4): off, after each whole UTC day, after each ISO week. */
    public const array DIGESTS = ['off', 'daily', 'weekly'];

    public static function defaults(): self
    {
        return new self(self::DEFAULTS['tag'], self::DEFAULTS['quarantine'], self::DEFAULTS['reject']);
    }

    /** @param array<string, mixed>|null $row a mail_spam_policies row, or null for the defaults */
    public static function fromRow(?array $row): self
    {
        if ($row === null || !array_key_exists('version', $row) || $row['version'] === null) {
            return self::defaults();
        }
        $score = static fn (mixed $v): ?int => $v === null ? null : (int) $v;
        // a value the code does not know is never handed on: mk-mail would refuse the whole answer
        $virus = static fn (string $key): string => in_array($row[$key] ?? null, self::VIRUS[$key], true) ? (string) $row[$key] : self::VIRUS_DEFAULTS[$key];
        return new self($score($row['tag_score']), $score($row['quarantine_score']), $score($row['reject_score']), true,
            (int) $row['version'], isset($row['updated_at']) ? (string) $row['updated_at'] : null, isset($row['updated_by_label']) ? (string) $row['updated_by_label'] : null,
            (bool) ($row['dmarc_reports'] ?? false),
            is_string($row['quarantine_digest'] ?? null) && in_array($row['quarantine_digest'], self::DIGESTS, true) ? $row['quarantine_digest'] : 'off',
            $virus('virus_scan'), $virus('virus_action'), $virus('virus_unscanned'), $virus('virus_outbound'),
            self::validSubjectTag($row['subject_tag'] ?? null) ? (string) $row['subject_tag'] : null);
    }

    /**
     * The thresholds an update asks for: each of tag, quarantine and reject a number of points with at most one
     * decimal, from 0.1 to 999.9, or null for off. One left out keeps its current value ($current, the defaults when
     * none is given); the result, all three, must rise where on. dmarc_reports (M5.6) is true or false, and also
     * keeps its value when left out, as do quarantine_digest (M6.4): off, daily or weekly, and the four virus
     * settings (VIRUS), and subject_tag (#1555): null for off, or 1 to 32 printable ASCII characters.
     *
     * @return array{tag: ?int, quarantine: ?int, reject: ?int, subject_tag: ?string, dmarc_reports: bool, quarantine_digest: string, virus_scan: string, virus_action: string, virus_unscanned: string, virus_outbound: string} the thresholds in tenths
     */
    public static function parse(mixed $body, ?self $current = null): array
    {
        if (!is_array($body) || ($body !== [] && array_is_list($body))) {
            throw Failure::field('', 'type', 'The body is an object with ' . self::FIELDS . '.');
        }
        $current ??= self::defaults();
        $errors = [];
        foreach (array_keys($body) as $key) {
            if (!in_array($key, self::OUTCOMES, true) && $key !== 'dmarc_reports' && $key !== 'quarantine_digest' && $key !== 'subject_tag' && !array_key_exists($key, self::VIRUS)) {
                $errors[] = ['pointer' => '/' . (is_string($key) ? $key : ''), 'code' => 'unknown_field', 'message' => 'Only ' . self::FIELDS . ' may be given.'];
            }
        }
        $virus = $current->virus();
        foreach (self::VIRUS as $key => $values) {
            if (!array_key_exists($key, $body)) {
                continue;
            }
            if (is_string($body[$key]) && in_array($body[$key], $values, true)) {
                $virus[$key] = $body[$key];
            } else {
                $errors[] = ['pointer' => "/$key", 'code' => 'enum', 'message' => "$key is $values[0] or $values[1]."];
            }
        }
        $subjectTag = $current->subjectTag;
        if (array_key_exists('subject_tag', $body)) {
            if ($body['subject_tag'] === null || self::validSubjectTag($body['subject_tag'])) {
                $subjectTag = $body['subject_tag'];
            } else {
                $errors[] = ['pointer' => '/subject_tag', 'code' => 'format', 'message' => 'subject_tag is null (off) or 1 to 32 printable ASCII characters without a space at either end, such as [SPAM].'];
            }
        }
        $digest = $current->quarantineDigest;
        if (array_key_exists('quarantine_digest', $body)) {
            if (is_string($body['quarantine_digest']) && in_array($body['quarantine_digest'], self::DIGESTS, true)) {
                $digest = $body['quarantine_digest'];
            } else {
                $errors[] = ['pointer' => '/quarantine_digest', 'code' => 'enum', 'message' => 'quarantine_digest is off, daily or weekly.'];
            }
        }
        $reports = $current->dmarcReports;
        if (array_key_exists('dmarc_reports', $body)) {
            if (is_bool($body['dmarc_reports'])) {
                $reports = $body['dmarc_reports'];
            } else {
                $errors[] = ['pointer' => '/dmarc_reports', 'code' => 'type', 'message' => 'dmarc_reports is true or false.'];
            }
        }
        $out = [];
        foreach (self::OUTCOMES as $key) {
            if (!array_key_exists($key, $body)) {
                $out[$key] = $current->$key;
                continue;
            }
            $tenths = self::tenths($body[$key]);
            if ($tenths === false) {
                $errors[] = ['pointer' => "/$key", 'code' => 'range', 'message' => "$key is a number of points from 0.1 to 999.9 with at most one decimal, or null for off."];
                continue;
            }
            $out[$key] = $tenths;
        }
        if ($errors === []) {
            $last = 0;
            $lastName = null;
            foreach (self::OUTCOMES as $key) {
                if ($out[$key] === null) {
                    continue;
                }
                if ($out[$key] <= $last) {
                    $errors[] = ['pointer' => "/$key", 'code' => 'order', 'message' => "$key must be higher than $lastName: the thresholds rise from tag to quarantine to reject."];
                }
                [$last, $lastName] = [$out[$key], $key];
            }
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        $out['subject_tag'] = $subjectTag;
        $out['dmarc_reports'] = $reports;
        $out['quarantine_digest'] = $digest;
        $out += $virus;
        /** @var array{tag: ?int, quarantine: ?int, reject: ?int, subject_tag: ?string, dmarc_reports: bool, quarantine_digest: string, virus_scan: string, virus_action: string, virus_unscanned: string, virus_outbound: string} $out */
        return $out;
    }

    /** Points as tenths: null stays null (off); false when not a number of points in range with one decimal at most. */
    private static function tenths(mixed $v): int|false|null
    {
        if ($v === null) {
            return null;
        }
        if (!is_int($v) && !is_float($v)) {
            return false;
        }
        if (is_float($v) && !is_finite($v) || $v < 0 || $v > self::MAX) {
            return false; // checked before the cast: a huge number is not an int
        }
        $tenths = (int) round($v * 10);
        if (abs($v * 10 - $tenths) > 1e-6 || $tenths < self::MIN || $tenths > self::MAX) {
            return false;
        }
        return $tenths;
    }

    /** Tenths as points for the API: 50 is 5, 75 is 7.5. */
    public static function points(?int $tenths): int|float|null
    {
        if ($tenths === null) {
            return null;
        }
        return $tenths % 10 === 0 ? intdiv($tenths, 10) : $tenths / 10;
    }

    /** @return array<string, mixed> */
    public function toApi(string $tenantPublicId): array
    {
        return [
            'object' => 'spam_policy',
            'tenant_id' => $tenantPublicId,
            'tag' => self::points($this->tag),
            'quarantine' => self::points($this->quarantine),
            'reject' => self::points($this->reject),
            'subject_tag' => $this->subjectTag,
            'dmarc_reports' => $this->dmarcReports,
            'quarantine_digest' => $this->quarantineDigest,
            ...$this->virus(),
            'custom' => $this->custom,
            'version' => $this->version,
            'updated_at' => Time::api($this->updatedAt),
            'updated_by' => $this->updatedBy,
        ];
    }

    /** @return array{tag: ?int, quarantine: ?int, reject: ?int} what /internal/v1 answers, in tenths */
    public function toInternal(): array
    {
        return ['tag' => $this->tag, 'quarantine' => $this->quarantine, 'reject' => $this->reject];
    }

    /** @return array{virus_scan: string, virus_action: string, virus_unscanned: string, virus_outbound: string} */
    public function virus(): array
    {
        return ['virus_scan' => $this->virusScan, 'virus_action' => $this->virusAction, 'virus_unscanned' => $this->virusUnscanned, 'virus_outbound' => $this->virusOutbound];
    }

    /**
     * virus_policy in /internal/v1's answers: received mail (scan, action, unscanned) and, from V4, sent mail
     * (outbound; a message that could not be scanned gets unscanned's choice too).
     *
     * @return array{scan: string, action: string, unscanned: string, outbound: string}
     */
    public function virusToInternal(): array
    {
        return ['scan' => $this->virusScan, 'action' => $this->virusAction, 'unscanned' => $this->virusUnscanned, 'outbound' => $this->virusOutbound];
    }
}
