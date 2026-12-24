<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Tenancy\SendingPolicy;
use Mailkern\Tenants\Tenant;
use PHPUnit\Framework\TestCase;

final class SendingPolicyTest extends TestCase
{
    public function testAnActiveTenantSends(): void
    {
        self::assertSame(['allowed' => true, 'reason' => null], SendingPolicy::for($this->tenant('active', null))->toApi());
    }

    public function testASuspendedTenantDoesNotSend(): void
    {
        self::assertSame(['allowed' => false, 'reason' => 'tenant_suspended'], SendingPolicy::for($this->tenant('suspended', null))->toApi());
    }

    public function testADeletedTenantDoesNotSendWhateverItsStatus(): void
    {
        foreach (['active', 'suspended'] as $status) {
            self::assertSame(['allowed' => false, 'reason' => 'tenant_deleted'], SendingPolicy::for($this->tenant($status, '2026-12-01 10:00:00.000'))->toApi(), $status);
        }
    }

    /** #1779: the expiry notice goes out for a suspended tenant or parent; not for a deleted one, nor over the limit. */
    public function testAnExpiryNoticePassesASuspensionAndNothingElse(): void
    {
        foreach ([$this->tenant('suspended', null), $this->child('suspended', null)] as $suspended) {
            self::assertTrue(SendingPolicy::for($suspended, true)->allowed);
            self::assertTrue(SendingPolicy::forDispatch($suspended, 0, null, null, true)->allowed);
            self::assertSame('tenant_suspended', SendingPolicy::forDispatch($suspended, 0)->reason);
        }
        foreach ([$this->tenant('suspended', '2026-12-01 10:00:00.000'), $this->child('suspended', '2026-12-01 10:00:00.000')] as $deleted) {
            self::assertSame('tenant_deleted', SendingPolicy::for($deleted, true)->reason);
        }
        self::assertSame('daily_limit_reached', SendingPolicy::forDispatch($this->tenant('suspended', null, ['daily_messages' => 1]), 1, null, null, true)->reason);
    }

    public function testWithoutALimitDispatchIsNeverHeldForUse(): void
    {
        self::assertTrue(SendingPolicy::forDispatch($this->tenant('active', null), 1_000_000)->allowed);
    }

    public function testAtTheDailyLimitDispatchIsHeldWithTheReasonInWords(): void
    {
        $tenant = $this->tenant('active', null, ['daily_messages' => 1000]);
        self::assertTrue(SendingPolicy::forDispatch($tenant, 999)->allowed);
        $held = SendingPolicy::forDispatch($tenant, 1000);
        self::assertSame(['allowed' => false, 'reason' => 'daily_limit_reached'], $held->toApi());
        self::assertSame('Held: the tenant\'s daily limit is reached (1,000 of 1,000 messages today, UTC). It is sent from 00:00 UTC, or sooner if the limit is raised.', $held->text);
        self::assertStringStartsWith(SendingPolicy::DAILY_LIMIT_HELD, (string) SendingPolicy::forDispatch($tenant, 1200)->text, 'over it too (a limit lowered during the day)');
    }

    public function testASuspendedOrDeletedTenantIsRefusedBeforeItsLimitIsAsked(): void
    {
        self::assertSame('tenant_suspended', SendingPolicy::forDispatch($this->tenant('suspended', null, ['daily_messages' => 1]), 0)->reason);
        self::assertSame('tenant_deleted', SendingPolicy::forDispatch($this->tenant('active', '2026-12-01 10:00:00.000', ['daily_messages' => 1]), 5)->reason);
    }

    public function testTheLimitReadsFromTheTenantAndOnlyPositiveWholeNumbersCount(): void
    {
        self::assertSame(250, $this->tenant('active', null, ['daily_messages' => 250])->dailyMessageLimit());
        self::assertNull($this->tenant('active', null)->dailyMessageLimit());
        self::assertNull($this->tenant('active', null, ['daily_messages' => 0])->dailyMessageLimit());
        // every known limit is in the answer (#1549, #1550 added three); one not set is null
        self::assertSame(['daily_messages' => 250, 'quarantine_bytes' => null, 'mail_storage_bytes' => null, 'mail_storage_messages' => null], $this->tenant('active', null, ['daily_messages' => 250])->toApi()['limits']);
    }

    public function testAChildInheritsItsParentsDeletionAndSuspensionButKeepsItsOwnStatus(): void
    {
        self::assertTrue(SendingPolicy::for($this->child('active', null))->allowed);
        $underSuspended = $this->child('suspended', null);
        self::assertSame(['allowed' => false, 'reason' => 'tenant_suspended'], SendingPolicy::for($underSuspended)->toApi());
        self::assertSame('active', $underSuspended->status);
        $underDeleted = $this->child('active', '2026-12-01 10:00:00.000');
        self::assertSame(['allowed' => false, 'reason' => 'tenant_deleted'], SendingPolicy::for($underDeleted)->toApi());
        self::assertTrue($underDeleted->isInactive());
        self::assertFalse($underDeleted->isDeleted(), 'its own record is not deleted');
    }

    public function testAParentsLimitCoversTheFamilyAndAChildsOwnLimitCoversTheChild(): void
    {
        $parent = $this->tenant('active', null, ['daily_messages' => 10]);
        self::assertTrue(SendingPolicy::forDispatch($parent, 2, null, 9)->allowed);
        self::assertSame('Held: the tenant\'s daily limit is reached (10 of 10 messages today, UTC). It is sent from 00:00 UTC, or sooner if the limit is raised.', SendingPolicy::forDispatch($parent, 2, null, 10)->text, 'the parent counts its children\'s messages');

        $child = $this->child('active', null, ['daily_messages' => 3]);
        self::assertTrue(SendingPolicy::forDispatch($child, 2, 10, 9)->allowed);
        self::assertStringContainsString('(3 of 3 messages today, UTC)', (string) SendingPolicy::forDispatch($child, 3, 10, 5)->text);
        $byParent = SendingPolicy::forDispatch($this->child('active', null), 1, 10, 10);
        self::assertSame('daily_limit_reached', $byParent->reason);
        self::assertSame(SendingPolicy::DAILY_LIMIT_HELD . '. It is sent from 00:00 UTC, or sooner if the limit is raised.', $byParent->text, 'no numbers of the parent');
        self::assertTrue(SendingPolicy::forDispatch($this->child('active', null), 1_000_000)->allowed, 'no limit above or on it');
    }

    /** @param array<string, mixed> $limits */
    private function tenant(string $status, ?string $deletedAt, array $limits = []): Tenant
    {
        return new Tenant(1, 'tnt_01M8XWD5G07WEQKMZM43QPQZYA', 'Acme', $status, 1, '2026-12-01 09:00:00.000', 'op@example.com', '2026-12-01 09:00:00.000', $deletedAt, $deletedAt === null ? null : 'op@example.com', $limits);
    }

    /** A live, active child whose parent has this status and deletion. @param array<string, mixed> $limits */
    private function child(string $parentStatus, ?string $parentDeletedAt, array $limits = []): Tenant
    {
        return new Tenant(2, 'tnt_01M8XWD5G0WTB02XDJYHEJRN9V', 'Customer One', 'active', 1, '2026-12-01 09:00:00.000', 'op@example.com', '2026-12-01 09:00:00.000', null, null, $limits, 1, 'tnt_01M8XWD5G07WEQKMZM43QPQZYA', $parentStatus, $parentDeletedAt);
    }
}
