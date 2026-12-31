<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailServerHealth;

/**
 * The mail server's backups for operators (#1724): platform_backups.get with each state and limit, its page, and the
 * dashboard's warning. mk-mail's health is a fake here, in the form its backupstatus package reports. The clock stands
 * at 2026-12-03 12:00:00 UTC.
 */
final class PlatformBackupsTest extends AppTestCase
{
    private const string STORE = '0b0c7a5e-0000-4000-8000-000000000001';
    private const string GONE = '0b0c7a5e-0000-4000-8000-000000000002';

    private FakeMailServerHealth $health;

    protected function setUp(): void
    {
        parent::setUp();
        $this->health = new FakeMailServerHealth();
        $this->services->useMailServerHealth($this->health);
    }

    public function testOnlyOperatorsReadIt(): void
    {
        $tenant = $this->mailTenant();
        $this->report(3600, 86400);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));

        $api = $this->httpAs($owner, 'GET', '/v1/platform/backups');
        self::assertSame([403, 'operator_required'], [$api->status, $api->data()['code'] ?? null]);
        self::assertSame(403, $this->http('GET', '/v1/platform/backups', $this->key($tenant, Scope::ALL)['secret'])->status);
        self::assertSame(401, $this->http('GET', '/v1/platform/backups')->status);
        self::assertSame(403, $this->browser($owner, 'GET', '/platform/backups')->status);
        self::assertSame(0, $this->health->calls, 'nothing refused reaches the mail server');
        self::assertNotContains('Backups', $this->texts($this->dom($this->browser($owner, 'GET', '/profile')), '//nav//a'));

        self::assertSame(200, $this->httpAs($this->operatorSession(), 'GET', '/v1/platform/backups')->status);
    }

    public function testTheBackupsAgeLimits(): void
    {
        $this->mailTenant();
        foreach ([
            [0, 'ok', 'ok'],
            [7 * 3600, 'ok', 'ok'],
            [7 * 3600 + 1, 'late', 'warning'],
            [13 * 3600, 'late', 'warning'],
            [13 * 3600 + 1, 'late', 'critical'],
        ] as [$age, $state, $level]) {
            $this->report($age, 86400);
            $b = $this->get()['backup'];
            self::assertSame([$state, $level, $age], [$b['state'], $b['level'], $b['last_good_age_seconds']], "$age seconds");
        }
    }

    public function testTheRestoreChecksStates(): void
    {
        $this->mailTenant();
        foreach ([[35 * 86400, 'ok', 'ok'], [35 * 86400 + 1, 'late', 'warning']] as [$age, $state, $level]) {
            $this->report(3600, $age);
            $c = $this->get()['restore_check'];
            self::assertSame([$state, $level], [$c['state'], $c['level']], "$age seconds");
        }
        // a failed check warns while an earlier passed one is still recent
        $this->health->answer['backups']['last_check'] = $this->checkRun(60, false, 2, 1);
        $this->health->answer['backups']['last_good_check'] = $this->checkRun(86400);
        $c = $this->get()['restore_check'];
        self::assertSame(['failed', 'warning', 2, 1, 86400], [$c['state'], $c['level'], $c['last']['missing'], $c['last']['damaged'], $c['last_good_age_seconds']]);
        // none ever
        unset($this->health->answer['backups']['last_check'], $this->health->answer['backups']['last_good_check']);
        $body = $this->get();
        self::assertSame(['ok', 'never_run', 'warning', null], [$body['backup']['state'], $body['restore_check']['state'], $body['restore_check']['level'], $body['restore_check']['last']]);
    }

    public function testAFailedRunNamesItsTenantsAndKeepsTheLastGoodOne(): void
    {
        $this->mailTenant();
        $this->report(6 * 3600, 86400);
        $this->health->answer['backups']['last_backup'] = $this->backupRun(60, false, 25, [self::STORE, self::GONE, '<script>']);
        $b = $this->get()['backup'];
        self::assertSame(['failed', 'critical', 25, 0, 25, 6 * 3600], [$b['state'], $b['level'], $b['last']['tenants'], $b['last']['tenants_backed_up'], $b['last']['tenants_failed'], $b['last_good_age_seconds']]);
        self::assertSame([[self::STORE, 'Acme'], [self::GONE, null]], array_map(static fn (array $t): array => [$t['store_id'], $t['name']], $b['last']['failed_tenants']));

        $x = $this->dom($this->browser($this->operatorSession(), 'GET', '/platform/backups'));
        self::assertSame(['failed', 'bad'], [$this->attr($x, '//*[@data-backup]/@data-state'), $this->attr($x, '//*[@data-backup]/@data-tone')]);
        self::assertSame(['Acme ' . self::STORE, 'A tenant that is no longer here ' . self::GONE], $this->texts($x, '//*[@data-failed-tenant]'));
        self::assertStringContainsString('And 23 more', $this->texts($x, '//*[@data-failed-more]')[0] ?? '');
        self::assertStringContainsString('6 hours ago', $this->texts($x, '//*[@data-backup]//*[@data-last-good]')[0] ?? '');
    }

    public function testNeverRunAndUnknown(): void
    {
        $states = function (): array {
            $b = $this->get();
            return [$b['unknown_reason'], $b['backup']['state'], $b['backup']['level'], $b['restore_check']['state'], $b['restore_check']['level']];
        };
        // no tenant has mail: nothing to back up, so no warning
        $this->health->answer['backups'] = ['state' => 'none'];
        self::assertSame([null, 'never_run', 'ok', 'never_run', 'ok'], $states());
        $this->health->fail = true;
        self::assertSame(['not_answering', 'unknown', 'ok', 'unknown', 'ok'], $states());

        $this->mailTenant();
        self::assertSame(['not_answering', 'unknown', 'warning', 'unknown', 'warning'], $states());
        $this->health->fail = false;
        self::assertSame([null, 'never_run', 'critical', 'never_run', 'warning'], $states());
        unset($this->health->answer['backups']);
        self::assertSame(['not_reported', 'unknown', 'warning', 'unknown', 'warning'], $states());

        // what does not hold what it should is unknown, never shown as it came
        $bad = $this->backupRun(60);
        $notGood = $this->backupRun(60, false, 1);
        foreach ([
            'soon', ['state' => 'unreadable'], ['state' => 'recorded', 'last_backup' => ['ok' => true]],
            ['state' => 'recorded', 'last_backup' => ['finished_at' => 'yesterday'] + $bad],
            ['state' => 'recorded', 'last_backup' => ['bytes' => -1] + $bad],
            ['state' => 'recorded', 'last_backup' => $bad, 'last_good_backup' => $notGood],
        ] as $answer) {
            $this->health->answer['backups'] = $answer;
            self::assertSame(['unreadable', 'unknown', 'warning', 'unknown', 'warning'], $states(), (string) json_encode($answer));
        }
    }

    /** The limits of the off-site copy (#1720) are the backup's, on the age of the backup in it: when the copy ran does not count. */
    public function testTheOffsiteCopysAgeLimits(): void
    {
        $this->mailTenant();
        foreach ([
            [7 * 3600, 'ok', 'ok'],
            [7 * 3600 + 1, 'late', 'warning'],
            [13 * 3600, 'late', 'warning'],
            [13 * 3600 + 1, 'late', 'critical'],
        ] as [$age, $state, $level]) {
            $this->report(3600, 86400);
            $this->offsite($this->copyRun(60, $age));
            $body = $this->get();
            $c = $body['offsite_copy'];
            self::assertSame([$state, $level, $age, $this->before($age), $this->before(60)], [$c['state'], $c['level'], $c['backup_age_seconds'], $c['backup_at'], $c['last_good_at']], "$age seconds");
            self::assertSame('ok', $body['backup']['state'], 'the backup itself is judged on its own');
        }
        // fresh, and with no backup in it at all
        $this->offsite($this->copyRun(60, null));
        $c = $this->get()['offsite_copy'];
        self::assertSame(['no_backup', 'critical', null, null], [$c['state'], $c['level'], $c['backup_at'], $c['backup_age_seconds']]);
    }

    public function testAFailedOffsiteCopyWarnsAndKeepsTheLastGoodOne(): void
    {
        $this->mailTenant();
        foreach ([[6 * 3600, 'warning'], [8 * 3600, 'warning'], [14 * 3600, 'critical']] as [$age, $level]) {
            $this->report(3600, 86400);
            $this->offsite($this->copyRun(60, null, false), $this->copyRun($age - 1800, $age));
            $c = $this->get()['offsite_copy'];
            self::assertSame(['failed', $level, ['finished_at' => $this->before(60), 'ok' => false], $this->before($age - 1800), $age], [$c['state'], $c['level'], $c['last'], $c['last_good_at'], $c['backup_age_seconds']], "$age seconds");
        }
        $x = $this->dom($this->browser($this->operatorSession(), 'GET', '/platform/backups'));
        self::assertSame(['failed', 'bad'], [$this->attr($x, '//*[@data-copy]/@data-state'), $this->attr($x, '//*[@data-copy]/@data-tone')]);
        self::assertSame(['Failed'], $this->texts($x, '//*[@data-copy-result]'));
        self::assertStringContainsString('The last copy failed.', $this->texts($x, '//*[@data-copy]//*[@data-words]')[0] ?? '');
        self::assertStringContainsString('14 hours ago', $this->texts($x, '//*[@data-copied-backup]')[0] ?? '');

        // failed, and never a good one
        $this->offsite($this->copyRun(60, null, false), null);
        $c = $this->get()['offsite_copy'];
        self::assertSame(['failed', 'critical', null, null], [$c['state'], $c['level'], $c['last_good_at'], $c['backup_at']]);
    }

    public function testAnOffsiteCopyNobodyReportsIsNeverOk(): void
    {
        $state = function (): array {
            $body = $this->get();
            return [$body['offsite_copy']['state'], $body['offsite_copy']['level'], $body['offsite_copy']['last']];
        };
        $page = function (): array {
            $x = $this->dom($this->browser($this->operatorSession(), 'GET', '/platform/backups'));
            return [$this->attr($x, '//*[@data-copy]/@data-tone'), $this->texts($x, '//*[@data-copy]//*[@data-words]')[0] ?? ''];
        };
        // nothing to back up: no warning, and still not ok
        $this->report(3600, 86400);
        $this->offsite(null);
        self::assertSame(['not_reported', 'ok', null], $state());
        self::assertSame('off', $page()[0]);
        $this->offsite($this->copyRun(60, null));
        self::assertSame(['no_backup', 'ok'], array_slice($state(), 0, 2));
        self::assertSame('off', $page()[0]);
        $this->offsite($this->copyRun(60, null, false), null);
        self::assertSame(['failed', 'warning'], array_slice($state(), 0, 2));

        $this->mailTenant();
        $this->offsite(null);
        self::assertSame(['not_reported', 'warning', null], $state());
        self::assertSame('warn', $page()[0]);
        self::assertStringStartsWith('Not reported.', $page()[1]);
        // an mk-mail from before the off-site copy, and one that reports no backups
        unset($this->health->answer['backups']['offsite']);
        self::assertSame(['not_reported', 'warning', null], $state());
        unset($this->health->answer['backups']);
        self::assertSame(['not_reported', 'warning', null], $state());
        $this->health->fail = true;
        self::assertSame(['unknown', 'warning', null], $state());
        self::assertStringContainsString('did not answer', $page()[1]);
        $this->health->fail = false;

        // a damaged file, and a report that does not hold what it should
        $this->report(3600, 86400);
        $good = $this->copyRun(60, 3600);
        foreach ([
            'soon', ['state' => 'unreadable'], ['state' => 'recorded'],
            ['state' => 'recorded', 'last_copy' => $good],
            ['state' => 'recorded', 'last_copy' => ['ok' => 1] + $good, 'last_good_copy' => $good],
            ['state' => 'recorded', 'last_copy' => ['finished_at' => 'today'] + $good, 'last_good_copy' => $good],
            ['state' => 'recorded', 'last_copy' => $good, 'last_good_copy' => ['backup_finished_at' => 'today'] + $good],
            ['state' => 'recorded', 'last_copy' => ['ok' => false] + $good, 'last_good_copy' => ['ok' => false] + $good],
            ['state' => 'recorded', 'last_copy' => ['ok' => false] + $good, 'last_good_copy' => 'none'],
        ] as $answer) {
            $this->health->answer['backups']['offsite'] = $answer;
            self::assertSame(['unreadable', 'warning', null], $state(), (string) json_encode($answer));
            self::assertSame('ok', $this->get()['backup']['state']);
        }
        self::assertSame('warn', $page()[0]);
        self::assertStringContainsString('cannot be read', $page()[1]);
        // the backups' own record is damaged: the copy is told all the same
        $this->health->answer['backups'] = ['state' => 'unreadable', 'offsite' => ['state' => 'recorded', 'last_copy' => $good, 'last_good_copy' => $good]];
        self::assertSame(['ok', 'ok'], array_slice($state(), 0, 2));
    }

    public function testThePage(): void
    {
        $this->mailTenant();
        $this->report(3600, 2 * 86400);
        $page = $this->browser($this->operatorSession(), 'GET', '/platform/backups');
        self::assertSame(200, $page->status, $page->body);
        $x = $this->dom($page);
        self::assertSame(['Backups'], $this->texts($x, '//aside//nav[@data-nav-platform]/a[@aria-current="page"]'));
        self::assertSame(['ok', 'ok'], [$this->attr($x, '//*[@data-backup]/@data-state'), $this->attr($x, '//*[@data-check]/@data-state')]);
        self::assertSame(['12 of 12'], $this->texts($x, '//*[@data-covered]'));
        self::assertSame(['Complete', 'Passed'], $this->texts($x, '//*[@data-result]'));
        self::assertSame([['3'], ['0']], [$this->texts($x, '//*[@data-missing]'), $this->texts($x, '//*[@data-damaged]')]);
        self::assertStringContainsString('1 hour ago', $this->texts($x, '//*[@data-backup]//*[@data-last-good]')[0] ?? '');
        // what it cannot tell, said plainly; and no way to start anything
        self::assertStringContainsString('Mailkern cannot see the copy itself', $this->texts($x, '//*[@data-offsite]')[0] ?? '');
        self::assertStringNotContainsString('does not check the copy', $page->body);
        self::assertSame(['ok', 'ok'], [$this->attr($x, '//*[@data-copy]/@data-state'), $this->attr($x, '//*[@data-copy]/@data-tone')]);
        self::assertSame(['Succeeded'], $this->texts($x, '//*[@data-copy-result]'));
        self::assertStringContainsString('1 hour ago', $this->texts($x, '//*[@data-copied-backup]')[0] ?? '');
        self::assertStringContainsString('hide an earlier failure', $this->texts($x, '//*[@data-check-limit]')[0] ?? '');
        self::assertSame(0, $x->query('//main//form | //main//button')->length);

        $this->health->fail = true;
        $away = $this->dom($this->browser($this->operatorSession(), 'GET', '/platform/backups'));
        self::assertSame(['unknown', 'warn'], [$this->attr($away, '//*[@data-backup]/@data-state'), $this->attr($away, '//*[@data-backup]/@data-tone')]);
        self::assertStringContainsString('did not answer', $this->texts($away, '//*[@data-backup]//*[@data-words]')[0] ?? '');
    }

    public function testTheDashboardWarns(): void
    {
        $this->mailTenant();
        $operator = $this->operatorSession();
        $items = function () use ($operator): array {
            $x = $this->dom($this->browser($operator, 'GET', '/dashboard'));
            $found = [];
            foreach ($x->query('//*[@data-attention-item="backup" or @data-attention-item="offsite_copy" or @data-attention-item="restore_check"]') ?: [] as $n) {
                \assert($n instanceof \DOMElement);
                $found[$n->getAttribute('data-attention-item')] = [$n->getAttribute('data-tone'), $n->getElementsByTagName('a')->item(0)?->getAttribute('href')];
            }
            return $found;
        };
        $this->report(3600, 86400);
        self::assertSame([], $items());
        $this->report(8 * 3600, 86400);
        self::assertSame(['backup' => ['warn', '/platform/backups']], $items());
        $this->report(14 * 3600, 36 * 86400);
        self::assertSame(['backup' => ['bad', '/platform/backups'], 'restore_check' => ['warn', '/platform/backups']], $items());
        // the off-site copy: failed, an old backup in a fresh one, and nobody reports it
        $this->report(3600, 86400);
        $this->offsite($this->copyRun(60, null, false), $this->copyRun(3600, 5400));
        self::assertSame(['offsite_copy' => ['warn', '/platform/backups']], $items());
        $this->offsite($this->copyRun(60, 14 * 3600));
        self::assertSame(['offsite_copy' => ['bad', '/platform/backups']], $items());
        $this->offsite(null);
        self::assertSame(['offsite_copy' => ['warn', '/platform/backups']], $items());
        $this->health->fail = true;
        self::assertSame(['backup' => ['warn', '/platform/backups']], $items(), 'one item when nothing can be read');
    }

    private function mailTenant(): Tenant
    {
        $tenant = $this->tenant('Acme');
        $this->db->execute('UPDATE tenants SET mail_store_id = ? WHERE id = ?', [self::STORE, $tenant->id]);
        return $tenant;
    }

    /** @return array<string, mixed> platform_backups.get as an operator, checked against its schema */
    private function get(): array
    {
        $r = $this->call($this->operatorActor(), 'platform_backups.get');
        self::assertSame(200, $r->status, (string) json_encode($r->body));
        $this->assertMatchesResponseSchema('platform_backups.get', 200, $r->body);
        return (array) $r->body;
    }

    /** A good backup and a passed check that ended these many seconds ago, and a good off-site copy of a recent backup. */
    private function report(int $backupAge, int $checkAge): void
    {
        $this->health->answer['backups'] = [
            'state' => 'recorded',
            'last_backup' => $this->backupRun($backupAge), 'last_good_backup' => $this->backupRun($backupAge),
            'last_check' => $this->checkRun($checkAge), 'last_good_check' => $this->checkRun($checkAge),
        ];
        $this->offsite($this->copyRun(1800, 3600));
    }

    /**
     * What mk-mail reports of the off-site copy; null for no file. The last good copy is the last one unless given.
     *
     * @param array<string, mixed>|null $last
     * @param array<string, mixed>|false|null $good
     */
    private function offsite(?array $last, array|false|null $good = false): void
    {
        $good = $good === false ? $last : $good;
        $this->health->answer['backups']['offsite'] = $last === null ? ['state' => 'none'] : ['state' => 'recorded', 'last_copy' => $last] + ($good === null ? [] : ['last_good_copy' => $good]);
    }

    /** @return array<string, mixed> a copy that ended this long ago, with a backup of that age in it */
    private function copyRun(int $age, ?int $backupAge, bool $ok = true): array
    {
        return ['finished_at' => $this->before($age), 'ok' => $ok, 'backup_finished_at' => $backupAge === null ? null : $this->before($backupAge)];
    }

    /**
     * @param list<string> $ids
     * @return array<string, mixed>
     */
    private function backupRun(int $age, bool $ok = true, int $failed = 0, array $ids = []): array
    {
        return ['started_at' => $this->before($age + 60), 'finished_at' => $this->before($age), 'ok' => $ok, 'tenant_count' => max(12, $failed), 'failed' => $failed, 'bytes' => 5_000_000]
            + ($ids === [] ? [] : ['failed_ids' => $ids]);
    }

    /** @return array<string, mixed> */
    private function checkRun(int $age, bool $ok = true, int $missing = 3, int $damaged = 0): array
    {
        return ['started_at' => $this->before($age + 60), 'finished_at' => $this->before($age), 'ok' => $ok, 'missing' => $missing, 'damaged' => $damaged];
    }

    private function before(int $seconds): string
    {
        return $this->clock->now()->modify("-$seconds seconds")->format('Y-m-d\TH:i:s\Z');
    }

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    private function attr(\DOMXPath $x, string $query): ?string
    {
        return $x->query($query)->item(0)?->nodeValue;
    }
}
