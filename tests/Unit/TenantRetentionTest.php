<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Tenants\Tenant;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

/**
 * The retention that applies to a tenant (slice 13): each setting is the tenant's own, else for a child its
 * parent's, else Mailkern's default (docs/PLAN.md decision 10); bodies are never kept longer than the ledger.
 * The soft bounce rule (#291) is resolved the same way.
 */
final class TenantRetentionTest extends TestCase
{
    /** @return iterable<string, array{0: array<string, ?int>, 1: ?array<string, ?int>, 2: array{message_bodies_days: int, ledger_days: int}}> */
    public static function settings(): iterable
    {
        yield 'nothing set: the defaults' => [[], null, ['message_bodies_days' => 3, 'ledger_days' => 30]];
        yield 'nulls are not set' => [['message_bodies_days' => null, 'ledger_days' => null], null, ['message_bodies_days' => 3, 'ledger_days' => 30]];
        yield 'its own' => [['message_bodies_days' => 7, 'ledger_days' => 90], null, ['message_bodies_days' => 7, 'ledger_days' => 90]];
        yield 'one of its own, a default for the other' => [['ledger_days' => 365], null, ['message_bodies_days' => 3, 'ledger_days' => 365]];
        yield 'bodies capped at a shorter ledger' => [['ledger_days' => 2], null, ['message_bodies_days' => 2, 'ledger_days' => 2]];
        yield 'bodies capped at the default ledger' => [['message_bodies_days' => 60], null, ['message_bodies_days' => 30, 'ledger_days' => 30]];
        yield 'a child without its own: its parent\'s' => [[], ['message_bodies_days' => 1, 'ledger_days' => 10], ['message_bodies_days' => 1, 'ledger_days' => 10]];
        yield 'a child\'s own comes first' => [['message_bodies_days' => 5, 'ledger_days' => 50], ['message_bodies_days' => 1, 'ledger_days' => 10], ['message_bodies_days' => 5, 'ledger_days' => 50]];
        yield 'a child mixes its own and its parent\'s, setting by setting' => [['ledger_days' => 60], ['message_bodies_days' => 14, 'ledger_days' => 10], ['message_bodies_days' => 14, 'ledger_days' => 60]];
        yield 'a child whose parent sets nothing: the defaults' => [[], [], ['message_bodies_days' => 3, 'ledger_days' => 30]];
    }

    /** @param array<string, ?int> $own @param ?array<string, ?int> $parent */
    #[DataProvider('settings')]
    public function testTheRetentionThatApplies(array $own, ?array $parent, array $expected): void
    {
        self::assertSame($expected + ['audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $this->tenant($own, $parent)->effectiveRetention());
    }

    /** @return iterable<string, array{0: array<string, ?int>, 1: ?array<string, ?int>, 2: array{audit_days: int, usage_days: int}}> */
    public static function auditAndUsage(): iterable
    {
        yield 'nothing set: 30 days each (#345)' => [[], null, ['audit_days' => 30, 'usage_days' => 30]];
        yield 'its own, longer' => [['audit_days' => 365, 'usage_days' => 90], null, ['audit_days' => 365, 'usage_days' => 90]];
        yield 'a child without its own: its parent\'s' => [[], ['audit_days' => 90], ['audit_days' => 90, 'usage_days' => 30]];
        yield 'a child\'s own comes first' => [['usage_days' => 31], ['audit_days' => 90, 'usage_days' => 400], ['audit_days' => 90, 'usage_days' => 31]];
        yield 'never less than 30, whatever is stored' => [['audit_days' => 1], ['usage_days' => 7], ['audit_days' => 30, 'usage_days' => 30]];
    }

    /** @param array<string, ?int> $own @param ?array<string, ?int> $parent @param array<string, int> $expected */
    #[DataProvider('auditAndUsage')]
    public function testTheAuditAndUsagePeriodsThatApply(array $own, ?array $parent, array $expected): void
    {
        self::assertSame($expected, array_intersect_key($this->tenant($own, $parent)->effectiveRetention(), $expected));
    }

    public function testAParentsSettingNeverReachesATopLevelTenant(): void
    {
        // A top-level tenant has no parent; a stray parent value (it cannot come from the database) is ignored.
        $tenant = new Tenant(1, 'ten_a', 'Acme', 'active', 1, '2026-12-03 12:00:00.000', 'system', '2026-12-03 12:00:00.000', null, null, retention: [], parentRetention: ['ledger_days' => 1, 'audit_days' => 400]);
        self::assertSame(['message_bodies_days' => 3, 'ledger_days' => 30, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $tenant->effectiveRetention());
    }

    public function testTheApiShowsTheTenantsOwnSettingAndWhatApplies(): void
    {
        $api = $this->tenant(['ledger_days' => 60, 'usage_days' => 45], ['message_bodies_days' => 14, 'audit_days' => 90])->toApi();
        self::assertSame(['message_bodies_days' => null, 'ledger_days' => 60, 'audit_days' => null, 'usage_days' => 45, 'trace_days' => null, 'quarantine_days' => null, 'mail_trash_days' => null, 'mail_junk_days' => null, 'mail_days' => null], $api['retention']);
        self::assertSame(['message_bodies_days' => 14, 'ledger_days' => 60, 'audit_days' => 90, 'usage_days' => 45, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $api['retention_effective']);
    }

    /** @return iterable<string, array{0: array<string, ?int>, 1: ?array<string, ?int>, 2: array{bounce_days: int, within_days: int}}> */
    public static function softBounceRules(): iterable
    {
        yield 'nothing set: 3 days within 14' => [[], null, ['bounce_days' => 3, 'within_days' => 14]];
        yield 'its own' => [['bounce_days' => 5, 'within_days' => 30], null, ['bounce_days' => 5, 'within_days' => 30]];
        yield 'never more days than the window holds' => [['within_days' => 2], null, ['bounce_days' => 2, 'within_days' => 2]];
        yield 'a child without its own: its parent\'s' => [[], ['bounce_days' => 2, 'within_days' => 5], ['bounce_days' => 2, 'within_days' => 5]];
        yield 'a child mixes its own and its parent\'s' => [['within_days' => 60], ['bounce_days' => 4, 'within_days' => 5], ['bounce_days' => 4, 'within_days' => 60]];
    }

    /** @param array<string, ?int> $own @param ?array<string, ?int> $parent */
    #[DataProvider('softBounceRules')]
    public function testTheSoftBounceRuleThatApplies(array $own, ?array $parent, array $expected): void
    {
        $tenant = new Tenant(
            2, 'ten_child', 'Child', 'active', 1, '2026-12-03 12:00:00.000', 'system', '2026-12-03 12:00:00.000', null, null,
            parentTenantId: $parent === null ? null : 1,
            softBounces: $own,
            parentSoftBounces: $parent ?? [],
        );
        self::assertSame($expected, $tenant->effectiveSoftBounces());
        self::assertSame(['bounce_days' => $own['bounce_days'] ?? null, 'within_days' => $own['within_days'] ?? null], $tenant->toApi()['soft_bounces']);
        self::assertSame($expected, $tenant->toApi()['soft_bounces_effective']);
    }

    /** @param array<string, ?int> $own @param ?array<string, ?int> $parent */
    private function tenant(array $own, ?array $parent): Tenant
    {
        return new Tenant(
            2, 'ten_child', 'Child', 'active', 1, '2026-12-03 12:00:00.000', 'system', '2026-12-03 12:00:00.000', null, null,
            parentTenantId: $parent === null ? null : 1,
            parentPublicId: $parent === null ? null : 'ten_parent',
            parentStatus: $parent === null ? null : 'active',
            retention: $own,
            parentRetention: $parent ?? [],
        );
    }
}
