<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;

/**
 * The mail server's backups, for operators (#1724), through platform_backups.get: did the last backup run, did it cover
 * every tenant, and has a restore been tried lately. Read-only. The API says no to anyone but an operator, and the page
 * shows that answer.
 */
final class PlatformBackupPages
{
    public const string BASE = '/platform/backups';
    /** The tone of each level of the API. */
    public const array TONES = ['ok' => 'ok', 'warning' => 'warn', 'critical' => 'bad'];

    private const array UNKNOWN = [
        'not_configured' => 'No mail server is set up here (MAILSERVER_URL), so there is nothing to read.',
        'not_answering' => 'The mail server did not answer, so how its backups go is not known just now.',
        'not_reported' => 'The mail server reports no backups: it has no mail store, or its version is older than this page.',
        'unreadable' => 'The mail server\'s backup record cannot be read. The next backup writes it again.',
    ];

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [['GET', self::BASE, 'index']];
    }

    /** @param array<string, string> $params */
    public function index(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('platform_backups.get');
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $b = (array) $result->body;
        $backup = (array) $b['backup'];
        $check = (array) $b['restore_check'];
        $unknown = self::UNKNOWN[(string) $b['unknown_reason']] ?? '';
        $lateHours = intdiv((int) $b[$backup['level'] === 'critical' ? 'critical_after_seconds' : 'late_after_seconds'], 3600);
        $checkDays = intdiv((int) $b['check_late_after_seconds'], 86400);
        return $this->pages->page($ctx, 'platform_backups/index.twig', [
            'title' => 'Backups',
            'active_nav' => 'platform_backups',
            'backup' => self::part($backup, match ($backup['state']) {
                'ok' => 'The last backup covered every tenant.',
                'late' => "No backup has covered every tenant for over $lateHours hours. One is due every 6 hours.",
                'failed' => 'The last backup did not cover every tenant.',
                'never_run' => 'No backup of every tenant has been recorded yet.',
                default => $unknown,
            }),
            'check' => self::part($check, match ($check['state']) {
                'ok' => 'The last restore check passed.',
                'late' => "No restore check has passed for over $checkDays days. One is due every month.",
                'failed' => 'The last restore check failed: that backup did not restore whole.',
                'never_run' => 'No restore check has been recorded yet.',
                default => $unknown,
            }),
        ]);
    }

    /**
     * @param array<string, mixed> $part
     * @return array<string, mixed>
     */
    private static function part(array $part, string $words): array
    {
        $age = $part['last_good_age_seconds'];
        return $part + ['tone' => self::TONES[$part['level']], 'ago' => is_int($age) ? PlatformDashboard::ago($age) : null, 'words' => $words];
    }
}
